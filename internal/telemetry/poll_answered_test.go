package telemetry

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
)

func pollRows(rows []Rollup, kind Kind) map[int64]Rollup {
	out := map[int64]Rollup{}
	for _, r := range rows {
		if r.Kind == kind {
			out[r.TS] = r
		}
	}
	return out
}

// Every poll the router could have answered is recorded, answered or not, so
// a window of failures reads as downtime; full and auxiliary polls alike.
func TestObserveRecordsEveryPollOutcome(t *testing.T) {
	s := testStore()
	ctx := context.Background()

	s.Observe(ctx, snapshot(1, 10, 100))
	failed := snapshot(1, 20, 0)
	failed.Err = context.DeadlineExceeded
	s.Observe(ctx, failed)
	aux := snapshot(1, 30, 0)
	aux.WANOnly = true
	s.Observe(ctx, aux)

	down := snapshot(1, 70, 0)
	down.Err = errors.New("dial tcp 192.0.2.1:443: connect: connection refused")
	s.Observe(ctx, down)
	downAux := snapshot(1, 80, 0)
	downAux.LogOnly, downAux.Err = true, errors.New("no route to host")
	s.Observe(ctx, downAux)

	rows := pollRows(s.Flush(at(130)), KindPollAnswered)
	if r := rows[0]; r.Cnt != 3 || r.Min != 0 || r.Max != 1 || r.Avg < 0.66 || r.Avg > 0.67 {
		t.Fatalf("window 0 = %+v, want 3 polls, 2 answered", r)
	}
	if r := rows[60]; r.Cnt != 2 || r.Max != 0 {
		t.Fatalf("window 60 = %+v, want 2 unanswered polls", r)
	}
}

// Each router's first window in a run is marked as begun part-way through
// (Rollup.RunStart), whatever another router did first: a slow first poll of
// one router can land after another's outcome has opened the next window,
// and its own window must still not be scored on this run's polls alone.
func TestEachRoutersFirstPollWindowIsMarkedAsARunStart(t *testing.T) {
	s := testStore()
	ctx := context.Background()
	s.Observe(ctx, snapshot(1, 70, 100))  // router 1 first, window 60
	s.Observe(ctx, snapshot(2, 50, 100))  // router 2's slow first poll, window 0
	s.Observe(ctx, snapshot(1, 130, 100)) // router 1 again, window 120
	got := map[[2]int64]bool{}
	for _, r := range s.Flush(at(200)) {
		if r.Kind == KindPollAnswered {
			got[[2]int64{r.DeviceID, r.TS}] = r.RunStart
		}
	}
	want := map[[2]int64]bool{{1, 60}: true, {2, 0}: true, {1, 120}: false}
	for k, v := range want {
		if marked, ok := got[k]; !ok || marked != v {
			t.Fatalf("router %d window %d: run start = %v (present %v), want %v", k[0], k[1], marked, ok, v)
		}
	}
}

// The main risk of availability: a controller that stopped, restarted or
// paused a device must not turn into router downtime. A poll the controller
// cut short itself, or never sent because it could not prepare it, records
// nothing, and with no poll there is no row at all. (The collector marks a
// poll cut short by its own stopping; poll_controller_test drives that.)
func TestObserveRecordsNothingForAPollTheControllerAbandoned(t *testing.T) {
	s := testStore()

	stopping, cancel := context.WithCancel(context.Background())
	cancel()
	paused := snapshot(1, 20, 0)
	paused.Err = context.Canceled
	s.Observe(context.Background(), paused)
	wrapped := snapshot(1, 25, 0)
	wrapped.Err = errors.Join(errors.New("collector: poll"), context.Canceled)
	s.Observe(context.Background(), wrapped)
	credential := snapshot(1, 30, 0)
	credential.Err = collector.NotAsked(errors.New("keyring: credential will not unseal"))
	s.Observe(context.Background(), credential)

	if rows := s.Flush(at(130)); len(rows) != 0 {
		t.Fatalf("abandoned polls wrote %+v, want nothing", rows)
	}

	// A poll that succeeded while the controller was stopping is still a
	// fact about the router.
	late := snapshot(1, 70, 100)
	s.Observe(stopping, late)
	if r := pollRows(s.Flush(at(190)), KindPollAnswered)[60]; r.Cnt != 1 || r.Avg != 1 {
		t.Fatalf("answered poll during shutdown = %+v, want one answered poll", r)
	}
}

// The round trip is recorded only from full polls the router answered, whose
// batch carried no deliberately paced call.
func TestObserveRecordsThePollRoundTripOfFullAnsweredPollsOnly(t *testing.T) {
	s := testStore()
	ctx := context.Background()
	timed := func(ts int64, d time.Duration) collector.Snapshot {
		snap := snapshot(1, ts, 100+ts)
		snap.AnsweredBy, snap.Duration = at(ts), d
		return snap
	}

	s.Observe(ctx, timed(10, 40*time.Millisecond))
	s.Observe(ctx, timed(20, 60*time.Millisecond))
	aux := timed(30, 5*time.Millisecond)
	aux.WANOnly = true
	s.Observe(ctx, aux)
	failed := timed(40, 3*time.Second)
	failed.Err = context.DeadlineExceeded
	s.Observe(ctx, failed)

	r, ok := pollRows(s.Flush(at(130)), KindPollRoundTrip)[0]
	if !ok || r.Cnt != 2 || r.Min != 40 || r.Max != 60 || r.Avg != 50 {
		t.Fatalf("round trip = %+v (ok=%v), want the two full polls, 40 and 60 ms", r, ok)
	}
}
