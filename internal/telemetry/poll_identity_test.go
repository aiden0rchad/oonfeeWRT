package telemetry

import (
	"context"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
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

// The rings evict independently: a poll that lost one reading to a full ring
// may keep others in rings with room. Such a poll is dropped whole, every
// reading of it in every series, so no row of the window holds a poll the
// window's radio-split record does not count (the lost reading may be its
// failed split). The window keeps its other polls, spans included, and a
// WAN-only poll's loss touches no other poll's rows.
func TestAPollThatLostAReadingIsDroppedWhole(t *testing.T) {
	ctx := context.Background()
	s := New(Options{Window: 60 * time.Second, Capacity: 3, IdleWindows: 2})
	if err := s.SetPollGeneration(1); err != nil {
		t.Fatal(err)
	}
	s.Observe(ctx, snapshot(1, 10, 100))
	s.Flush(at(70))
	// The clock steps back into the flushed window: poll B (with memory), then
	// C and E without, then D in the next window. D evicts B from every ring
	// that is full (load, split); B's memory reading has room and stays.
	noMemory := func(ts, uptime int64) collector.Snapshot {
		snap := snapshot(1, ts, uptime)
		snap.Memory = collector.Memory{}
		return snap
	}
	s.Observe(ctx, snapshot(1, 20, 110))
	s.Observe(ctx, noMemory(30, 120))
	s.Observe(ctx, noMemory(40, 130))
	s.Observe(ctx, noMemory(70, 160))
	// Device 2: WAN-only polls that a full ring evicts, beside a later full
	// poll in the same window that loses nothing. Every poll writes
	// poll_answered, so the evicted ones are the oldest of all five.
	wan := func(ts int64) collector.Snapshot {
		return collector.Snapshot{DeviceID: 2, At: at(ts), WANOnly: true, WAN: &collector.WANProbe{Up: true}}
	}
	for _, ts := range []int64{15, 16, 17, 18} {
		s.Observe(ctx, wan(ts))
	}
	s.Observe(ctx, snapshot(2, 19, 100))
	rows := s.Flush(at(130))
	byKind := map[Kind]Rollup{}
	for _, row := range rows {
		if row.DeviceID == 1 && row.TS == 0 {
			byKind[row.Kind] = row
		}
	}
	split, ok := byKind[KindPollRadioSplit]
	if !ok || split.Cnt != 2 || split.PollFirst == 0 || split.PollLast != split.PollFirst+1 {
		t.Fatalf("stepped-back window's poll record = %+v, want polls C and E only", split)
	}
	if mem, kept := byKind[KindMemPct]; kept {
		t.Fatalf("evicted poll B kept its memory reading: %+v", mem)
	}
	for kind, row := range byKind {
		if row.PollFirst < split.PollFirst || row.PollLast > split.PollLast {
			t.Errorf("%s spans %d..%d, outside the record's %d..%d", kind, row.PollFirst, row.PollLast, split.PollFirst, split.PollLast)
		}
	}
	var other *Rollup
	for i, row := range rows {
		if row.DeviceID == 2 && row.Kind == KindPollRadioSplit {
			other = &rows[i]
		}
	}
	if other == nil || other.Cnt != 1 || other.PollFirst == 0 {
		t.Fatalf("device 2's full poll record = %+v, want its one poll with its span", other)
	}
	// The evicted polls are forgotten once their window drains: a later poll
	// stepped back into it is kept, span and all.
	s.Observe(ctx, snapshot(1, 50, 170))
	for _, row := range s.Flush(at(190)) {
		if row.DeviceID == 1 && row.TS == 0 && (row.Cnt != 1 || row.PollFirst == 0) {
			t.Fatalf("%s after the window drained = %+v, want the one later poll", row.Kind, row)
		}
	}
}
