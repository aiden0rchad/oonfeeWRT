package daemon

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

// Through the production connect callback and sink: a credential the
// controller cannot unseal ends the poll before anything is sent, so it is
// no poll at all; a refusal the router gave stays an unanswered poll even
// when the daemon is shutting down while it handles it.
func TestDaemonRecordsOnlyPollsThatReachedTheRouter(t *testing.T) {
	d := openDaemon(t)
	ctx := context.Background()
	at := time.Now().Unix()
	dev := &store.Device{MAC: "02:00:00:00:99:01", Host: "127.0.0.1", Port: 1, Name: "sealed",
		Scheme: "http", AdoptedAt: &at, CredEnc: []byte("not a sealed credential")}
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		t.Fatal(err)
	}

	_, err := d.target(dev).Connect(ctx)
	if !errors.Is(err, collector.ErrNotAsked) {
		t.Fatalf("connect with an unreadable credential = %v, want a not-asked failure", err)
	}
	sink := d.sink()
	sink.Observe(ctx, collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: time.Unix(100, 0), Err: err})

	shuttingDown, cancel := context.WithCancel(ctx)
	cancel()
	refused := collector.Snapshot{DeviceID: dev.ID, MAC: dev.MAC, At: time.Unix(110, 0),
		Err: errors.Join(errors.New("dial tcp 127.0.0.1:1"), syscall.ECONNREFUSED)}
	sink.Observe(shuttingDown, refused)

	polls, answered := 0, 0.0
	for _, row := range d.Samples.Flush(time.Unix(600, 0)) {
		if row.Kind == telemetry.KindPollAnswered {
			polls += row.Cnt
			answered += row.Avg * float64(row.Cnt)
		}
	}
	if polls != 1 || answered != 0 {
		t.Fatalf("polls %d, answered %v; want the refusal alone, unanswered", polls, answered)
	}
}
