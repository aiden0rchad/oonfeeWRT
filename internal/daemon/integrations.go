package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

func (d *Daemon) ReadWireGuard(ctx context.Context, deviceID int64) (integrations.WireGuardResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	unavailable := func() integrations.WireGuardResult {
		return integrations.WireGuardUnavailable(deviceID,
			"WireGuard evidence is unavailable. Check router reachability, explicitly install the optional helper if wanted, and grant only its separate read ACL. No installation or permission change was attempted.")
	}
	release, err := d.deviceOps.acquire(ctx, deviceID)
	if err != nil {
		return unavailable(), nil
	}
	defer release()
	device, err := d.Store.DeviceByID(ctx, deviceID)
	if err != nil {
		return unavailable(), err
	}
	if !device.Adopted() {
		return unavailable(), nil
	}
	// The live helper check obeys the same guards as polling: no router
	// call while the device is paused, while an apply holds it, or when
	// this controller runs no collector (controller mode).
	collector := d.collectorRef()
	if device.Paused() || collector == nil || collector.Quiesced(deviceID) {
		return integrations.WireGuardUnavailable(deviceID,
			"The live helper check is not run while polling of this device is paused, while a change is being applied, "+
				"or when this controller does not poll routers. The WireGuard tab shows the last polled read."), nil
	}
	defer collector.Quiesce(deviceID)()
	// Quiesce can wait out a poll in flight, and a pause can commit
	// meanwhile. Under the pause gate the row is read again and the call
	// made, so a pause either commits after the call or is seen here; the
	// call goes to that row's router only.
	defer d.livePause.hold(deviceID)()
	if fresh, err := d.Store.DeviceByID(ctx, deviceID); err != nil || fresh.Paused() || !fresh.Adopted() || fresh.MAC != device.MAC {
		return integrations.WireGuardUnavailable(deviceID,
			"The live helper check was not run: the device was paused, un-adopted or replaced while it waited. "+
				"The WireGuard tab shows the last polled read."), nil
	} else {
		device = fresh
	}
	client, err := d.Connect(ctx, device)
	if err != nil {
		return unavailable(), nil
	}
	defer client.Close()
	var raw integrations.WireGuardRaw
	if err := client.Call(ctx, "oonfeewrt-agent", "wireguard", nil, &raw); err != nil {
		return unavailable(), nil
	}
	return integrations.ParseWireGuard(deviceID, raw), nil
}

// livePauseGate is a read-write lock per device: live checks share it, a
// pause's commit takes it alone (Daemon.livePause).
type livePauseGate struct {
	mu    sync.Mutex
	locks map[int64]*sync.RWMutex
}

func (g *livePauseGate) lock(id int64) *sync.RWMutex {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.locks == nil {
		g.locks = map[int64]*sync.RWMutex{}
	}
	l := g.locks[id]
	if l == nil {
		l = &sync.RWMutex{}
		g.locks[id] = l
	}
	return l
}

// hold is a live check's share, from its last pause check to the end of its
// router call.
func (g *livePauseGate) hold(id int64) (release func()) {
	l := g.lock(id)
	l.RLock()
	return l.RUnlock
}

// holdForPause is a pause commit's exclusive hold: it waits out live checks
// in flight (at most their 15 s limit).
func (g *livePauseGate) holdForPause(id int64) (release func()) {
	l := g.lock(id)
	l.Lock()
	return l.Unlock
}
