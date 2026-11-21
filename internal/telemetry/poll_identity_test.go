package telemetry

import (
	"context"
	"testing"
	"time"
)

// Each rollup carries the span of polls that wrote it. A poll observed after
// its window was flushed lands in a later flush whose span lies wholly after
// the first one's, so the two flushes' rows for one window can be told apart;
// a window holding a reading from no poll has no span; and a store of a later
// generation (a restart) draws every identity above the old one's.
func TestRollupsCarryTheSpanOfThePollsThatWroteThem(t *testing.T) {
	ctx := context.Background()
	find := func(rows []Rollup, kind Kind) Rollup {
		t.Helper()
		for _, row := range rows {
			if row.DeviceID == 1 && row.Kind == kind && row.TS == 0 {
				return row
			}
		}
		t.Fatalf("no %s row in %+v", kind, rows)
		return Rollup{}
	}
	s := testStore()
	if err := s.SetPollGeneration(1); err != nil {
		t.Fatal(err)
	}
	s.Observe(ctx, snapshot(1, 10, 100))
	s.Observe(ctx, snapshot(1, 20, 110))
	s.Gauge(SeriesKey{DeviceID: 1, Kind: KindLoad1}, 30, 0.2)
	first := s.Flush(at(70))
	marker := find(first, KindPollRadioSplit)
	if marker.Cnt != 2 || marker.PollFirst == 0 || marker.PollLast != marker.PollFirst+1 {
		t.Fatalf("poll record = %+v, want two consecutive polls", marker)
	}
	if mem := find(first, KindMemPct); mem.PollFirst != marker.PollFirst || mem.PollLast != marker.PollLast {
		t.Fatalf("memory row span %d..%d, want the record's %d..%d", mem.PollFirst, mem.PollLast, marker.PollFirst, marker.PollLast)
	}
	if load := find(first, KindLoad1); load.Cnt != 3 || load.PollFirst != 0 || load.PollLast != 0 {
		t.Fatalf("a window with a reading from no poll has span %d..%d (cnt %d), want none", load.PollFirst, load.PollLast, load.Cnt)
	}

	// Begun inside the flushed window, observed after the flush.
	s.Observe(ctx, snapshot(1, 50, 140))
	late := find(s.Flush(at(130)), KindPollRadioSplit)
	if late.Cnt != 1 || late.PollFirst != late.PollLast || late.PollFirst <= marker.PollLast {
		t.Fatalf("late poll record = %+v, want one poll after %d", late, marker.PollLast)
	}

	if err := s.SetPollGeneration(2); err == nil {
		t.Fatal("a store that has polled accepted a new generation")
	}
	restarted := testStore()
	if err := restarted.SetPollGeneration(2); err != nil {
		t.Fatal(err)
	}
	restarted.Observe(ctx, snapshot(1, 10, 100))
	again := find(restarted.Flush(at(70)), KindPollRadioSplit)
	if again.PollFirst <= late.PollLast {
		t.Fatalf("the next generation's poll %d is not above the old store's last %d", again.PollFirst, late.PollLast)
	}
}

// A window that lost a reading to a full ring no longer holds every poll that
// wrote it, so none of the device's rows for it carries a span: the polls left
// could otherwise make the record vouch for a poll whose failed split was the
// reading lost (the rings evict independently, so another series may still
// hold that poll's reading). Windows that lost nothing keep their spans.
func TestAWindowThatLostAReadingClaimsNoPolls(t *testing.T) {
	ctx := context.Background()
	s := New(Options{Window: 60 * time.Second, Capacity: 2, IdleWindows: 2})
	if err := s.SetPollGeneration(1); err != nil {
		t.Fatal(err)
	}
	s.Observe(ctx, snapshot(1, 10, 100))
	s.Flush(at(70))
	// The clock steps back into the flushed window: two more polls land in
	// it, then one in the next window evicts the first of them.
	s.Observe(ctx, snapshot(1, 20, 110))
	s.Observe(ctx, snapshot(1, 30, 120))
	s.Observe(ctx, snapshot(1, 70, 160))
	s.Gauge(SeriesKey{DeviceID: 2, Kind: KindLoad1}, 20, 0.2)
	var lossy, kept, other int
	for _, row := range s.Flush(at(130)) {
		switch {
		case row.DeviceID == 2:
			other++
		case row.TS == 0:
			lossy++
			if row.PollFirst != 0 || row.PollLast != 0 {
				t.Errorf("%s/%s in the window that lost a reading has span %d..%d, want none", row.Kind, row.Key, row.PollFirst, row.PollLast)
			}
		default:
			kept++
			if row.PollFirst == 0 || row.PollLast != row.PollFirst {
				t.Errorf("%s/%s in the next window has span %d..%d, want its one poll", row.Kind, row.Key, row.PollFirst, row.PollLast)
			}
		}
	}
	if lossy == 0 || kept == 0 || other != 1 {
		t.Fatalf("rows: %d in the lossy window, %d in the next, %d of the other device", lossy, kept, other)
	}
	// The loss is forgotten once its window is drained: a later poll stepped
	// back into it again is spanned as usual.
	s.Observe(ctx, snapshot(1, 40, 170))
	for _, row := range s.Flush(at(190)) {
		if row.TS == 0 && row.PollFirst == 0 {
			t.Fatalf("%s after the lossy window was drained has no span", row.Kind)
		}
	}
}
