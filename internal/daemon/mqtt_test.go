package daemon

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/mqttpub"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// readHeader reads one packet's type byte and remaining length.
func readHeader(r *bufio.Reader) (byte, int, error) {
	first, err := r.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	length, shift := 0, 0
	for {
		c, err := r.ReadByte()
		if err != nil {
			return 0, 0, err
		}
		length |= int(c&0x7f) << shift
		shift += 7
		if c&0x80 == 0 {
			return first, length, nil
		}
	}
}

// stalledBroker accepts the MQTT connection, reads what the publisher sends
// up to the topic of its first device state, and then never reads again: the
// publisher's write of that device state stays blocked part way, as net.Pipe
// has no buffer. stalled is closed at that point.
func stalledBroker(t *testing.T, stalled chan<- struct{}) func(context.Context, integrations.MQTTConfig, func(net.Conn) error) (net.Conn, error) {
	var once sync.Once
	return func(_ context.Context, _ integrations.MQTTConfig, hold func(net.Conn) error) (net.Conn, error) {
		client, server := net.Pipe()
		t.Cleanup(func() { server.Close() })
		if err := hold(client); err != nil {
			return nil, err
		}
		go func() {
			r := bufio.NewReader(server)
			if _, length, err := readHeader(r); err != nil || func() error { _, err := io.CopyN(io.Discard, r, int64(length)); return err }() != nil {
				return
			}
			if _, err := server.Write([]byte{0x20, 0x02, 0x00, 0x00}); err != nil {
				return
			}
			for {
				kind, length, err := readHeader(r)
				if err != nil {
					return
				}
				var topic []byte
				if kind>>4 == 3 {
					var size [2]byte
					if _, err := io.ReadFull(r, size[:]); err != nil {
						return
					}
					topic = make([]byte, int(size[0])<<8|int(size[1]))
					if _, err := io.ReadFull(r, topic); err != nil {
						return
					}
					length -= 2 + len(topic)
					if strings.Contains(string(topic), "/devices/") {
						once.Do(func() { close(stalled) })
						return // the rest of this device state is never read
					}
				}
				if _, err := io.CopyN(io.Discard, r, int64(length)); err != nil {
					return
				}
			}
		}()
		return client, nil
	}
}

// A broker that stops reading part way through a device state never slows
// the poll loop: the real poll sink, with its store writes, keeps its pace
// while the publisher's write is stuck for the whole of a 30-second I/O
// timeout.
func TestStalledMQTTBrokerNeverSlowsPolling(t *testing.T) {
	ctx := context.Background()
	d := openDaemon(t)
	if d.api == nil || d.api.MQTT == nil {
		t.Fatal("the daemon has no MQTT publisher")
	}
	adopted := int64(1)
	dev := &store.Device{MAC: "02:00:00:00:00:19", Host: "192.0.2.19", Name: "ap", Role: "ap", AdoptedAt: &adopted}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}
	stalled := make(chan struct{})
	publisher := d.api.MQTT
	publisher.Load = func(context.Context) (mqttpub.Setting, error) {
		return mqttpub.Setting{Config: &integrations.MQTTConfig{Host: "broker.example.test", Port: 1883, TopicPrefix: "oonfeewrt",
			ClientID: "oonfeewrt0a1b2c3d4e5f"}, Enabled: true}, nil
	}
	publisher.Dial = stalledBroker(t, stalled)
	// The setting above is not in the database, so the store would refuse
	// to record retained devices for it and no device state would be sent.
	publisher.Retained = func(context.Context, int64, []int64) error { return nil }
	publisher.IOTimeout = 30 * time.Second
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		publisher.Run(runCtx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case <-stalled:
	case <-time.After(5 * time.Second):
		t.Fatalf("the publisher never started a device state: %+v", publisher.Status())
	}
	// What the broker read in full (the status message) counts as sent; the
	// device state stuck part way must not move the count.
	sentBefore := publisher.Status().Published

	sink := d.sink()
	start := time.Now()
	var slowest time.Duration
	for i := range 40 {
		at := time.Unix(int64(1000+60*i), 0)
		s := collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: at, Uptime: int64(3600 + 60*i)}
		if i%4 == 3 {
			s = collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, Tier: collector.Baseline, At: at, Err: errors.New("connection refused")}
		}
		began := time.Now()
		observed := make(chan struct{})
		go func() {
			defer close(observed)
			sink.Observe(ctx, s)
		}()
		select {
		case <-observed:
		case <-time.After(10 * time.Second):
			t.Fatalf("poll %d still waiting on the stalled broker after 10s", i)
		}
		slowest = max(slowest, time.Since(began))
	}
	// One poll waiting on the broker would take the 30-second timeout.
	if slowest > 3*time.Second || time.Since(start) > 15*time.Second {
		t.Fatalf("polls waited on the broker: slowest %v, 40 polls in %v", slowest, time.Since(start))
	}
	if s := publisher.Status(); s.State != "connected" || s.Published != sentBefore {
		t.Fatalf("the broker was meant to stay stalled inside a device state: %+v (sent %d before)", s, sentBefore)
	}
}
