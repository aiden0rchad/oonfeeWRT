package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// The real collector feeding the real store, against routers that answer
// nothing: one refusing every connection, and one that hangs until the
// controller gives up on it. No router is contacted.

func harnessCollector(s *Store) *collector.Collector {
	return collector.New(s, collector.Options{
		Baseline: 40 * time.Millisecond, Focused: 20 * time.Millisecond,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func pollOutcomes(s *Store) (polls, answered int) {
	for _, r := range s.Flush(time.Now().Add(time.Hour)) {
		if r.Kind == KindPollAnswered {
			polls += r.Cnt
			answered += int(r.Avg*float64(r.Cnt) + 0.5)
		}
	}
	return polls, answered
}

// hanging blocks every connection until the controller cancels it, then
// fails the way a dial cut short does: a network error wrapping the cause.
func hanging(entered chan<- struct{}) collector.Connect {
	return func(ctx context.Context) (*ubus.Client, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, fmt.Errorf("dial tcp 192.0.2.1:443: %w", ctx.Err())
	}
}

func TestARouterThatRefusesEveryPollIsRecordedAsUnanswered(t *testing.T) {
	s := testStore()
	c := harnessCollector(s)
	c.Add(collector.Target{DeviceID: 1, MAC: "02:00:5e:00:00:01", Name: "down",
		Connect: func(context.Context) (*ubus.Client, error) {
			return nil, errors.New("dial tcp 192.0.2.1:443: connect: connection refused")
		}})
	c.Start(context.Background())
	time.Sleep(300 * time.Millisecond)
	c.Stop()
	polls, answered := pollOutcomes(s)
	if polls == 0 || answered != 0 {
		t.Fatalf("refused router: %d polls, %d answered; want unanswered polls", polls, answered)
	}
}

// A controller stopping while a poll is in flight must not record that poll
// as one the router failed to answer.
func TestStoppingTheControllerMidPollRecordsNoOutage(t *testing.T) {
	s := testStore()
	c := harnessCollector(s)
	entered := make(chan struct{}, 1)
	c.Add(collector.Target{DeviceID: 1, MAC: "02:00:5e:00:00:01", Name: "slow", Connect: hanging(entered)})
	c.Start(context.Background())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the poll never began")
	}
	c.Stop()
	if polls, _ := pollOutcomes(s); polls != 0 {
		t.Fatalf("a poll cut short by shutdown was recorded (%d polls)", polls)
	}
}

// Pausing a device (Park) or removing it mid-poll records nothing, and while
// it stays paused the controller makes no poll, so it writes no row at all.
func TestPausingOrRemovingADeviceMidPollRecordsNoOutage(t *testing.T) {
	for name, stop := range map[string]func(*collector.Collector, int64){
		"park":   (*collector.Collector).Park,
		"remove": (*collector.Collector).Remove,
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore()
			c := harnessCollector(s)
			entered := make(chan struct{}, 1)
			c.Add(collector.Target{DeviceID: 1, MAC: "02:00:5e:00:00:01", Name: "slow", Connect: hanging(entered)})
			c.Start(context.Background())
			defer c.Stop()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the poll never began")
			}
			stop(c, 1)
			time.Sleep(200 * time.Millisecond)
			if polls, _ := pollOutcomes(s); polls != 0 {
				t.Fatalf("%s mid-poll recorded %d polls, want none", name, polls)
			}
		})
	}
}
