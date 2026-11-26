package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// The whole path against the mock router: the fleet decides which devices
// carry the usteer read, a real poll takes it, and the report says what the
// router answered. A device whose access predates the grant is never asked.
func TestSteeringStatusFromALivePoll(t *testing.T) {
	for _, tc := range []struct {
		mode, want string
	}{
		{"present", steeringRunning},
		{"absent", steeringNotRunning},
		{"partial", steeringPartial},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			addr := startMock(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			admin := ubus.New(ubus.Options{Host: addr})
			if err := admin.Login(ctx, "root", "good"); err != nil {
				t.Fatal(err)
			}
			defer admin.Close()
			if err := admin.Call(ctx, "__test", "set_usteer", map[string]any{"mode": tc.mode}, nil); err != nil {
				t.Fatal(err)
			}

			d := openDaemon(t)
			granted := seedSteeringAP(t, d, "02:00:00:00:35:a1", "granted", addr, capability.Present)
			older := seedSteeringAP(t, d, "02:00:00:00:35:a2", "older-access", addr, capability.NotObservable)
			if err := d.StartCollector(ctx, collector.Options{Baseline: 200 * time.Millisecond, Log: quietLogger()}); err != nil {
				t.Fatal(err)
			}
			for {
				if _, ok := d.steering.get(granted); ok {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("no usteer reading arrived")
				case <-time.After(50 * time.Millisecond):
				}
			}
			if _, ok := d.steering.get(older); ok {
				t.Fatal("a device without the grant was read")
			}
			res, err := d.SteeringStatusReport(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range res.Devices {
				want := tc.want
				if row.DeviceID == older {
					want = steeringAccessNeeded
				}
				if row.State != want {
					t.Errorf("%s: %q, want %q (%s)", row.DeviceName, row.State, want, row.Reason)
				}
			}
		})
	}
}

// A grant restored after a revocation re-probes Present -> Present, but the
// poller can still hold the token it logged in with while the grant was gone.
// A refused reading is the sign: the re-probe drops it (and the poller's
// session), while an answered reading under an unchanged grant is kept.
func TestReprobeDropsARefusedReadingWhenTheGrantIsUnchanged(t *testing.T) {
	addr := startMock(t)
	ctx := context.Background()
	d := openDaemon(t)
	refused := seedSteeringAP(t, d, "02:00:00:00:35:b1", "refused", addr, capability.Present)
	answered := seedSteeringAP(t, d, "02:00:00:00:35:b2", "answered", addr, capability.Present)
	denied := collector.SteeringPart{Asked: true, Cause: collector.CausePermission, Err: "access denied"}
	d.steering.put(collector.Snapshot{DeviceID: refused, At: time.Now(),
		Steering: &collector.SteeringRead{Local: denied, Remote: denied}})
	ok := collector.SteeringPart{Asked: true, Nodes: []collector.SteeringNode{}}
	d.steering.put(collector.Snapshot{DeviceID: answered, At: time.Now(),
		Steering: &collector.SteeringRead{Local: ok, Remote: ok}})
	for _, id := range []int64{refused, answered} {
		if _, err := d.Reprobe(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, held := d.steering.get(refused); held {
		t.Error("a refused reading survived a re-probe that proved the grant")
	}
	if _, held := d.steering.get(answered); !held {
		t.Error("an answered reading was dropped though the grant did not change")
	}
}

func seedSteeringAP(t *testing.T, d *Daemon, mac, name, host string, grant capability.State) int64 {
	t.Helper()
	dev := seedAP(t, d, mac, name, host, capability.Present)
	caps, err := deviceCaps(dev)
	if err != nil {
		t.Fatal(err)
	}
	caps.Set(capability.FeatSteeringRead, grant)
	caps.Radios = []capability.Radio{{Section: "radio0", Device: "radio0", Band: "5g"}}
	blob, _ := json.Marshal(caps)
	dev.CapsJSON = string(blob)
	if err := d.Store.UpsertDevice(context.Background(), dev); err != nil {
		t.Fatal(err)
	}
	return dev.ID
}
