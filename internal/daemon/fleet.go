package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
	"github.com/aiden0rchad/oonfeewrt/internal/topology"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// StartCollector begins polling every adopted device in the inventory that an
// operator has not paused.
//
// Devices that are not adopted are skipped rather than failed: a pending device
// has no credential to unseal, and polling it would produce a stream of
// authentication errors that look like a broken device instead of one that has
// simply not been set up yet. A paused device is skipped because the pause is
// persisted precisely so that a restart does not undo it.
func (d *Daemon) StartCollector(ctx context.Context, opts collector.Options) error {
	if opts.Log == nil {
		opts.Log = d.Log
	}
	c := collector.New(d.sink(), opts)

	devices, err := d.Store.Devices(ctx)
	if err != nil {
		return err
	}
	adopted := 0
	for _, dev := range devices {
		if !dev.Adopted() || dev.Paused() {
			continue
		}
		c.Add(d.target(dev))
		adopted++
	}
	c.Start(ctx)

	// Once, at startup: collect anything a previous run left behind (a device
	// removed while the daemon was down, or a crash between the cascade and the
	// sweep). One scan at boot, not one every five minutes.
	if err := d.Store.SweepOrphans(ctx); err != nil {
		d.Log.Error("could not sweep orphaned telemetry at startup", "err", err)
	}

	d.mu.Lock()
	d.collector = c
	d.mu.Unlock()
	d.Log.Info("collector started", "devices", adopted, "skipped", len(devices)-adopted)
	return nil
}

// target builds the collector's view of a device.
//
// Connect is a closure rather than a pre-opened client because the collector
// calls it again after dropping a session, and because a device that is offline
// when the daemon starts must not prevent the daemon from starting.
func (d *Daemon) target(dev *store.Device) collector.Target {
	id, mac, name := dev.ID, dev.MAC, dev.Name
	baselineSeconds := max(0, dev.PollInterval)
	if baselineSeconds > int((15*time.Minute)/time.Second) {
		// Older databases may contain values accepted before the API capped the
		// control. Keep radio/topology refresh truthful without requiring a data
		// rewrite merely to normalize a scheduling option.
		baselineSeconds = int((15 * time.Minute) / time.Second)
	}
	baseline := time.Duration(baselineSeconds) * time.Second
	functions := deviceFunctions(dev)
	airtimeSplit, steering, dsaPorts, swconfigPorts, thermalNoGrant := false, false, false, false, false
	if caps, err := deviceCaps(dev); err == nil {
		airtimeSplit = caps.State(capability.FeatAirtimeSplit).Buildable()
		// Decided, not Present: Absent also proves the grant (the router just
		// had no usteer when probed), and the poll is what notices a later
		// install. Monitor-only access never carries the grant, and a device
		// that is not an access point has nothing for usteer to steer.
		steering = dev.Configurable() && functions.Wireless() &&
			caps.State(capability.FeatSteeringRead) == capability.Present
		// Port reads (Phase 28a) only on a device given the switch function
		// whose probe found a readable switch. All three shipped ACLs grant
		// them, monitor-only included, so no management mode is excluded.
		if functions.Switches() {
			switch caps.SwitchPortSource() {
			case capability.SwitchPortsDSA:
				dsaPorts = true
			case capability.SwitchPortsSwconfig:
				swconfigPorts = true
			}
		}
		// Temperature is read on every management mode (all three shipped
		// ACLs grant it). Only a probe that saw the read refused holds it
		// back; Unknown, including caps stored before Phase 32, still asks,
		// and a refusal then is held like any other.
		thermalNoGrant = caps.State(capability.FeatThermalRead) == capability.NotObservable
	}
	return collector.Target{
		DeviceID: id, MAC: mac, Name: name, Class: dev.Class,
		Gateway:        functions.Routes(),
		WiredOnly:      !functions.Wireless(),
		AirtimeSplit:   airtimeSplit,
		Steering:       steering,
		DSAPorts:       dsaPorts,
		SwconfigPorts:  swconfigPorts,
		ThermalNoGrant: thermalNoGrant,
		ConnectionKey:  deviceConnectionKey(dev),
		Baseline:       baseline,
		Connect: func(ctx context.Context) (*ubus.Client, error) {
			// Re-read the row each time: the address, the certificate pin and
			// the credential can all have changed since the collector started,
			// and a stale copy would keep dialling somewhere that has moved.
			// A failure here, before anything is sent, is the controller's
			// own and says nothing about the router (collector.NotAsked).
			fresh, err := d.Store.DeviceByMAC(ctx, mac)
			if err != nil {
				return nil, collector.NotAsked(err)
			}
			return d.Connect(ctx, fresh)
		},
	}
}

func deviceConnectionKey(dev *store.Device) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q\x00%q\x00%d\x00%q\x00%q\x00",
		dev.MAC, dev.Host, dev.Port, dev.Scheme, dev.CertFP)
	_, _ = h.Write(dev.CredEnc)
	return hex.EncodeToString(h.Sum(nil))
}

// Track brings an adopted device into the poll loop, or refreshes its target,
// and takes a paused one out of it.
//
// The pause is read from the store under trackMu rather than taken from dev:
// callers pass rows they read earlier (an ACL refresh, a re-probe, adoption's
// in-memory record), and one read before a pause landed must not re-register
// the poller the pause just removed. A pause commits before it re-tracks, so
// whichever Track takes the lock after the commit sees it.
//
// It fails closed. When the stored pause cannot be read, no poller is added;
// one already running is left alone unless the caller's own row says paused.
// Taking a device out is always by Park, which sends the router nothing.
func (d *Daemon) Track(dev *store.Device) {
	c := d.collectorRef()
	if c == nil || !dev.Adopted() {
		return
	}
	d.trackMu.Lock()
	defer d.trackMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	fresh, err := d.Store.DeviceByID(ctx, dev.ID)
	cancel()
	switch {
	case errors.Is(err, store.ErrNotFound):
		// Deleted since the caller read it; deletion removes its own poller.
		return
	case err != nil:
		d.Log.Warn("could not re-read a device's pause, so it was not added to the poll loop",
			"device", dev.ID, "err", err)
		if dev.Paused() {
			c.Park(dev.ID)
			d.forgetLiveStations(dev.ID)
		}
		return
	case fresh.Paused():
		c.Park(dev.ID)
		d.forgetLiveStations(dev.ID)
		return
	}
	c.Add(d.target(dev))
}

// Park takes a device out of the poll loop without contacting it. The pause
// endpoint calls it once the pause has committed and before anything re-reads
// the row, so a store that cannot be read afterwards cannot leave the device
// polled. Under trackMu, so a Track holding a row read before the pause either
// finishes first and is undone here, or runs after and reads the pause.
func (d *Daemon) Park(deviceID int64) {
	c := d.collectorRef()
	if c == nil {
		return
	}
	d.trackMu.Lock()
	defer d.trackMu.Unlock()
	c.Park(deviceID)
	d.forgetLiveStations(deviceID)
}

// registerDevice makes inventory identity creation and collector registration
// atomic with deletion's post-commit purge. Without this boundary SQLite can
// reuse the deleted ID while deleteDevice still holds old process state, and
// that purge can erase the replacement's samples, ownership, subscriptions,
// and freshly registered poller.
func (d *Daemon) registerDevice(ctx context.Context, dev *store.Device) error {
	d.telemetryLifecycle.Lock()
	defer d.telemetryLifecycle.Unlock()
	if err := d.Store.UpsertDevice(ctx, dev); err != nil {
		return err
	}
	d.Track(dev)
	return nil
}

// Untrack removes a device from the poll loop, for un-adoption or deletion.
//
// It also sweeps telemetry whose series row the device cascade took with it.
// That sweep is a full scan of both rollup tables, which is why it lives here
// rather than on the five-minute tick: it should run when something can
// actually be orphaned, not every five minutes to find nothing.
func (d *Daemon) Untrack(deviceID int64) {
	if c := d.collectorRef(); c != nil {
		c.Remove(deviceID)
	}
	d.purgeDeviceState(deviceID)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.Store.SweepOrphans(ctx); err != nil {
		d.Log.Error("could not sweep orphaned telemetry", "err", err)
	}
}

// purgeDeviceState is the single identity boundary for process-local state.
// SQLite may reuse an INTEGER PRIMARY KEY immediately after deletion, so every
// cache keyed by that number must become unknown before a replacement can be
// observed. The collector is removed first; Remove is an emission barrier, so
// an old in-flight poll cannot repopulate these maps after this returns.
func (d *Daemon) purgeDeviceState(deviceID int64) {
	d.telemetryLifecycle.Lock()
	defer d.telemetryLifecycle.Unlock()
	d.purgeDeviceStateLocked(deviceID)
}

// handOverWitness gives the alert evaluator what a device being deleted
// proved about clients, before purgeDeviceStateLocked forgets it.
func (d *Daemon) handOverWitness(device *store.Device) {
	d.mu.Lock()
	apiServer := d.api
	var seenBy map[string]collector.ClientPresence
	if state := d.lastPresence[device.ID]; state != nil {
		seenBy = make(map[string]collector.ClientPresence, len(state.seenBy))
		for source, seen := range state.seenBy {
			seenBy[source] = maps.Clone(seen)
		}
	}
	d.mu.Unlock()
	if apiServer != nil && len(seenBy) > 0 {
		apiServer.RememberRemovedWitness(device, seenBy)
	}
}

// purgeDeviceStateLocked requires telemetryLifecycle. deleteDevice already
// holds it across the database identity boundary and calls this form directly.
func (d *Daemon) purgeDeviceStateLocked(deviceID int64) {
	if d.Samples != nil {
		d.Samples.ForgetDevice(deviceID)
	}

	d.mu.Lock()
	delete(d.lastVitals, deviceID)
	delete(d.lastStations, deviceID)
	delete(d.lastPresence, deviceID)
	delete(d.lastNetworks, deviceID)
	apiServer, maint := d.api, d.maint
	d.mu.Unlock()
	// Flushes waiting for a successful write may hold the device's rows.
	if maint != nil {
		maint.ForgetDevice(deviceID)
	}

	d.meshes.forget(deviceID)
	d.roaming.forget(deviceID)
	d.steering.forget(deviceID)
	d.ports.remove(deviceID)
	d.wireGuard.remove(deviceID)
	d.reprobes.forget(deviceID)

	d.sinkMu.Lock()
	delete(d.sinkUp, deviceID)
	delete(d.sinkKnown, deviceID)
	delete(d.sinkFirmware, deviceID)
	logs, topologyIngest, cascadeIngest := d.logIngest, d.topologyIngest, d.cascadeIngest
	d.sinkMu.Unlock()
	if logs != nil {
		logs.forgetDevice(deviceID)
	}
	if topologyIngest != nil {
		topologyIngest.forgetDevice(deviceID)
	}
	if cascadeIngest != nil {
		cascadeIngest.forgetDevice(deviceID)
	}

	// The last neighbour result embeds a fleet roster. Invalidate the whole
	// cycle rather than trying to edit a historical result into a new identity.
	d.nbrMu.Lock()
	d.lastNeighbourRun = nil
	d.nbrMu.Unlock()

	if apiServer != nil && apiServer.Hub != nil {
		apiServer.Hub.ForgetDevice(deviceID)
	}
}

// Focus raises a device to the focused poll rate while a UI screen shows it.
// The returned function releases it and is safe to call more than once.
func (d *Daemon) Focus(deviceID int64) func() {
	if c := d.collectorRef(); c != nil {
		return c.Focus(deviceID)
	}
	return func() {}
}

func (d *Daemon) collectorRef() *collector.Collector {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.collector
}

// sink records what the poll loop learns.
//
// Phase 0 keeps this deliberately small — last_seen, poll state, and the
// transitions worth an event. Telemetry rollups are a later concern; what
// matters now is that reachability changes are recorded once, on the edge,
// rather than every interval. A device that has been down for a day should
// appear in the log once, not 1,440 times.
func (d *Daemon) sink() collector.Sink {
	d.sinkMu.Lock()
	if d.sinkUp == nil {
		d.sinkUp = map[int64]bool{}
		d.sinkKnown = map[int64]bool{}
		d.sinkFirmware = map[int64]string{}
	}
	if d.logIngest == nil {
		d.logIngest = newLogIngestor(d.Store)
	}
	if d.topologyIngest == nil {
		d.topologyIngest = newTopologyIngestor(d.Store)
	}
	if d.cascadeIngest == nil {
		d.cascadeIngest = newCascadeGrouper(
			d.Store, d.Log, cascadeOfflineWindow, cascadeOnlineWindow, true)
	}
	logs, topologyIngest, cascadeIngest := d.logIngest, d.topologyIngest, d.cascadeIngest
	d.sinkMu.Unlock()
	return collector.SinkFunc(func(ctx context.Context, s collector.Snapshot) {
		// After the poll is recorded: the publisher only marks the device
		// and reads its state later, on its own goroutine (D31).
		defer d.mqttPolled(s.DeviceID)
		if s.WANOnly || s.LogOnly {
			// A minute auxiliary poll carries no fresh uptime, load, clients or
			// topology. Consume only the payloads explicitly marked present;
			// telemetry also records whether the router answered it.
			d.Samples.Observe(ctx, s)
			// A router that stops answering its minute poll may still hold a
			// fresh-looking full poll; its presence proofs stand only until the
			// next full poll reads them again.
			if s.Outcome() == collector.PollUnanswered {
				d.recordPresenceFailure(s.DeviceID, s.At)
			}
			if s.LogOnly && s.LogsFresh {
				if err := logs.record(ctx, s.DeviceID, s.At, s.LogEpoch, s.Logs); err != nil {
					d.Log.Error("could not ingest auxiliary OpenWrt log page", "device", s.MAC, "err", err)
				}
			}
			for _, deg := range s.Degraded {
				d.Log.Debug("auxiliary poll degraded", "device", s.MAC,
					"detail", deg.String(), "permanent", deg.Permanent)
			}
			return
		}
		d.sinkMu.Lock()
		wasUp, seen := d.sinkUp[s.DeviceID], d.sinkKnown[s.DeviceID]
		d.sinkUp[s.DeviceID], d.sinkKnown[s.DeviceID] = s.OK(), true
		lastFW := d.sinkFirmware[s.DeviceID]
		if s.Board != nil {
			d.sinkFirmware[s.DeviceID] = s.Board.Release.Description
		}
		d.sinkMu.Unlock()

		d.meshes.put(s)
		d.roaming.put(s)
		d.steering.put(s)
		d.ports.put(s)
		d.recordWireGuard(ctx, s)

		id := s.DeviceID
		switch {
		case !s.OK():
			if err := topologyIngest.unavailable(ctx, s); err != nil {
				d.Log.Error("could not mark topology sources unavailable", "device", s.MAC, "err", err)
			}
			if !seen || wasUp {
				d.Log.Warn("device unreachable", "device", s.MAC, "err", s.Err)
				if err := d.Store.LogEvent(ctx, store.Event{
					DeviceID: &id, Category: "device", Severity: "warning",
					Event:  "device.unreachable",
					Detail: map[string]any{"error": s.Err.Error(), "tier": string(s.Tier)},
				}); err != nil {
					d.Log.Error("could not persist device unreachable event", "device", s.MAC, "err", err)
				}
				if err := cascadeIngest.observe(ctx, cascadeOffline, id, s.At); err != nil {
					d.Log.Error("could not group device unreachable event", "device", s.MAC, "err", err)
				}
				_ = d.Store.SetLastSeen(ctx, id, s.At.Unix(), "backoff")
			}
			// Telemetry records only that the router did not answer.
			d.Samples.Observe(ctx, s)
			// The station cache and the vitals are not replaced by a failed
			// poll, so their radio claims would otherwise outlive the evidence.
			// The live channel is told too: an open panel otherwise keeps its
			// last frame's counts until that frame's window runs out.
			d.withdrawRadioEvidence(id)
			d.withdrawCPU(id, "the router did not answer the last poll, so there is no current CPU reading; "+
				"the figure follows two answered polls later")
			d.withdrawTemp(id, "the router did not answer the last poll, so there is no current temperature")
			d.recordPresenceFailure(id, s.At)
			d.publishLive(s)
			return
		case !wasUp && seen:
			d.Log.Info("device reachable again", "device", s.MAC)
			if err := d.Store.LogEvent(ctx, store.Event{
				DeviceID: &id, Category: "device", Severity: "info",
				Event: "device.reachable",
			}); err != nil {
				d.Log.Error("could not persist device reachable event", "device", s.MAC, "err", err)
			}
			if err := cascadeIngest.observe(ctx, cascadeOnline, id, s.At); err != nil {
				d.Log.Error("could not group device reachable event", "device", s.MAC, "err", err)
			}
		}

		lastSeenRecorded := true
		if err := d.Store.SetLastSeen(ctx, id, s.At.Unix(), string(s.Tier)); err != nil {
			lastSeenRecorded = false
			d.Log.Error("could not record last_seen", "device", s.MAC, "err", err)
		}
		if s.LogsFresh && lastSeenRecorded {
			if err := logs.record(ctx, id, s.At, s.LogEpoch, s.Logs); err != nil {
				d.Log.Error("could not ingest OpenWrt log page", "device", s.MAC, "err", err)
			}
		}
		if lastSeenRecorded {
			if err := topologyIngest.record(ctx, s); err != nil {
				d.Log.Error("could not persist topology observation", "device", s.MAC, "err", err)
			}
		}

		// Into the ring. Nothing reaches the database here: raw samples are
		// drained on the five-minute tick, in one transaction (decision D4).
		d.Samples.Observe(ctx, s)
		d.recordClients(ctx, s)
		d.recordLiveVitals(s)
		// Publish timestamped presence before the untimestamped station map.
		// An API read may otherwise observe a newly associated MAC without the
		// poll time that proves it current. The reverse intermediate state is
		// safe: evidence can exist briefly before RF enrichment catches up.
		d.recordLivePresence(s)
		d.recordLiveStations(s)
		d.publishLive(s)

		// Record the firmware every time the board is re-read. Without this the
		// column stays empty forever: nothing else writes it after adoption.
		if s.Board != nil {
			if err := d.Store.SetFirmware(ctx, id, s.Board.Release.Description); err != nil {
				d.Log.Debug("could not record firmware", "device", s.MAC, "err", err)
			}
		}

		// A firmware change invalidates the capability snapshot: a new build can
		// add or remove ubus objects, and rendering against a stale registry is
		// how a screen offers a control the device no longer has. So this does
		// not merely say so — it re-probes, in the background, because the poll
		// callback must return and a probe is dozens of calls.
		if s.Board != nil && lastFW != "" && s.Board.Release.Description != lastFW {
			d.Log.Warn("device firmware changed; re-probing its capabilities",
				"device", s.MAC, "from", lastFW, "to", s.Board.Release.Description)
			_ = d.Store.LogEvent(ctx, store.Event{
				DeviceID: &id, Category: "device", Severity: "warning",
				Event: "device.firmware_changed",
				Detail: map[string]any{
					"from": lastFW, "to": s.Board.Release.Description,
				},
			})
			d.reprobeAfterFirmwareChange(id, s.MAC, lastFW,
				s.Board.Release.Description)
		}

		// Degradations are logged at debug: they are a standing property of a
		// device's ACL or driver, not an event, and logging them per poll would
		// bury everything else.
		for _, deg := range s.Degraded {
			d.Log.Debug("poll degraded", "device", s.MAC, "detail", deg.String(),
				"permanent", deg.Permanent)
		}
	})
}

// mqttPolled tells the MQTT publisher a device was polled. It never waits:
// the publisher takes a lock no network call holds and queues the device.
func (d *Daemon) mqttPolled(deviceID int64) {
	d.mu.Lock()
	apiServer := d.api
	d.mu.Unlock()
	if apiServer != nil {
		apiServer.MQTT.DevicePolled(deviceID)
	}
}

func (d *Daemon) stopCascadeEvents(ctx context.Context) error {
	d.sinkMu.Lock()
	grouper := d.cascadeIngest
	d.sinkMu.Unlock()
	if grouper == nil {
		return nil
	}
	return grouper.stopAndFlush(ctx)
}

// StartMaintenance begins the telemetry tick: drain the ring into rollups, fold
// the hourly ladder, prune to retention.
//
// Separate from StartCollector so a caller can poll without persisting — which
// the integration tests do, and which is the honest split anyway: collecting and
// keeping are different decisions.
func (d *Daemon) StartMaintenance(ctx context.Context) {
	m := telemetry.NewMaintainer(d.Store, d.Samples, d.Log)
	m.Lifecycle = &d.telemetryLifecycle
	if d.api != nil {
		// Idle sessions and lapsed login lockouts expire on the same cadence.
		// They want a periodic sweep, not a timer each.
		m.AfterTick = d.api.Sweep
	}
	done := make(chan struct{})

	// Its own cancellation, derived from the caller's. Shutdown must be able to
	// trigger the final flush directly rather than relying on whoever owns ctx
	// to have cancelled it first — Close is called on paths where nobody has.
	mctx, cancel := context.WithCancel(ctx)

	d.mu.Lock()
	if d.maint != nil {
		d.mu.Unlock()
		cancel()
		return
	}
	d.maint, d.maintDone, d.maintStop = m, done, cancel
	d.mu.Unlock()

	go func() {
		defer close(done)
		alertDone := make(chan struct{})
		go func() {
			defer close(alertDone)
			if d.api != nil && d.api.Alerts != nil {
				d.api.Alerts.Run(mctx)
			}
		}()
		mqttDone := make(chan struct{})
		go func() {
			defer close(mqttDone)
			if d.api != nil && d.api.MQTT != nil {
				d.api.MQTT.Run(mctx)
			}
		}()
		defer func() { <-mqttDone }()
		adguardDone := make(chan struct{})
		go func() {
			defer close(adguardDone)
			if d.api != nil && d.api.AdGuardHistory != nil {
				d.api.AdGuardHistory.Run(mctx)
			}
		}()
		defer func() { <-adguardDone }()
		snmpDone := make(chan struct{})
		go func() {
			defer close(snmpDone)
			if d.api != nil && d.api.SNMP != nil {
				d.api.SNMP.Run(mctx)
			}
		}()
		defer func() { <-snmpDone }()
		m.Run(mctx)
		<-alertDone
	}()
	d.Log.Info("telemetry maintenance started", "interval", m.Interval)
}

// stopMaintainer runs the final flush and waits for it.
//
// Waiting is the point: Run performs one last drain when its context is
// cancelled, and returning before that lands would defeat the whole reason for
// having it.
func (d *Daemon) stopMaintainer() error {
	d.mu.Lock()
	m, done, cancel := d.maint, d.maintDone, d.maintStop
	d.maint, d.maintDone, d.maintStop = nil, nil, nil
	d.mu.Unlock()
	if m == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-time.After(30 * time.Second):
		d.Log.Error("the final telemetry flush did not finish; this window is lost")
		return errors.New("daemon: final telemetry flush did not finish")
	}
}

// recordClients writes the client inventory a poll saw.
//
// This is a database write per poll, which the rollup path deliberately avoids —
// and it is justified differently. The inventory is small (one row per host,
// updated in place), it is what makes the Client Devices screen exist at all
// between focused polls, and it is bounded by the number of things on the LAN
// rather than by time. Telemetry is unbounded in time, which is why that goes
// through the ring instead.
func (d *Daemon) recordClients(ctx context.Context, s collector.Snapshot) {
	if len(s.Networks) != 0 {
		d.mu.Lock()
		if d.lastNetworks == nil {
			d.lastNetworks = map[int64][]collector.Network{}
		}
		d.lastNetworks[s.DeviceID] = s.Networks
		d.mu.Unlock()
	}
	// Completeness does not matter here: a station that was listed is a
	// positive sighting whatever another BSS failed to answer.
	stations, _ := s.LiveStations()
	if len(s.Hosts) == 0 && len(stations) == 0 {
		return
	}
	// The device's own interfaces show up in its ARP table. Listing a router as
	// a client of itself is confusing, and it would be counted in the fleet
	// client total.
	own := map[string]bool{}
	for _, iface := range s.Interfaces {
		if iface.MAC != "" {
			own[strings.ToLower(iface.MAC)] = true
		}
	}
	withoutGateway := d.noAdoptedGatewayFor(ctx, s)
	seen := make([]store.SeenClient, 0, len(s.Hosts))
	hosts := make(map[string]bool, len(s.Hosts))
	for _, h := range s.Hosts {
		if own[h.MAC] {
			continue
		}
		hosts[h.MAC] = true
		ipv4, scope := classifyHostIPv4(s, h.IPv4)
		c := store.SeenClient{DeviceID: s.DeviceID, MAC: h.MAC, Name: h.Name,
			IPv4: ipv4, Scope: scope}
		if withoutGateway {
			c.InventoryScope = scopeWithoutGateway(scope, joinedClient(stations[h.MAC]))
		}
		seen = append(seen, c)
	}
	if withoutGateway {
		// An access point that is not the router often has no neighbour entry
		// for its own stations, so the association is all there is to go on.
		// No DeviceID: this is an inventory row, and the per-device
		// observation MAC policy reads is made from addresses only.
		for mac, sightings := range stations {
			if hosts[mac] || own[mac] || !joinedClient(sightings) {
				continue
			}
			seen = append(seen, store.SeenClient{MAC: mac, Scope: store.ScopeLocal})
		}
	}
	if err := d.Store.UpsertClients(ctx, seen, s.At.Unix()); err != nil {
		d.Log.Error("could not record clients", "device", s.MAC, "err", err)
	}
}

// noAdoptedGatewayFor reports whether no adopted gateway, managed or monitor
// only, is on the network this device reaches its router through. That is so
// when the fleet has none, and also for an access point on another subnet whose
// own router is not adopted: a gateway elsewhere says nothing about its clients.
//
// Which networks a gateway is on is its own answer, upstream side included: a
// gateway whose WAN is the access point's LAN sees the same hosts, and the two
// must not give the shared inventory row different answers.
//
// False when the devices cannot be read, when an adopted device's stored
// functions are invalid, since it may be the gateway, and until every gateway
// has reported its networks: the ordinary rules then stand.
func (d *Daemon) noAdoptedGatewayFor(ctx context.Context, s collector.Snapshot) bool {
	devices, err := d.Store.Devices(ctx)
	if err != nil {
		d.Log.Warn("could not tell whether a gateway is adopted; client scopes follow the default route", "err", err)
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	adopted := false
	for _, dev := range devices {
		if !dev.Adopted() {
			continue
		}
		adopted = true
		if dev.FunctionError != "" {
			return false
		}
		if model.DeviceFunctionsOf(dev.Functions, dev.Role).Routes() &&
			(dev.ID == s.DeviceID || !apartFrom(s.Networks, d.lastNetworks[dev.ID])) {
			return false
		}
	}
	return adopted
}

// apartFrom reports whether a gateway's networks are shown to share no address
// with any network carrying the device's default route.
func apartFrom(device, gateway []collector.Network) bool {
	compared := false
	for _, network := range device {
		if !network.Upstream {
			continue
		}
		ours, err := netip.ParsePrefix(network.CIDR)
		if err != nil {
			return false
		}
		for _, other := range gateway {
			theirs, err := netip.ParsePrefix(other.CIDR)
			if err != nil || ours.Overlaps(theirs) {
				return false
			}
			compared = true
		}
	}
	return compared
}

// joinedClient reports whether a MAC is on an access point's network as a
// client. A station hostapd has not authorized may still be sending a wrong
// password, and a 4-address station is a wireless bridge's backhaul.
func joinedClient(sightings []collector.LiveStation) bool {
	for _, st := range sightings {
		if st.Authorized && !st.WDS {
			return true
		}
	}
	return false
}

// scopeWithoutGateway is a host's inventory scope where no adopted gateway
// serves the network, "" when the device's own answer stands.
//
// "Upstream" is read from the interface that carries the device's default
// route. On a router that is the far side. On an access point it is the LAN
// itself, because the router is reached through it, so every client of that
// network came out upstream and was left out of every count. Having joined one
// of our own access points proves a client is on this network. A host that is
// only a neighbour there is on neither side of anything: it may be a wired
// client, or the router.
//
// That holds however many networks the device has. The inventory row is shared
// by the fleet, so an access point with a guest network that kept saying
// "upstream" would undo what one without it says, at every poll.
func scopeWithoutGateway(scope string, joined bool) string {
	if joined {
		return store.ScopeLocal
	}
	if scope == store.ScopeUpstream {
		return store.ScopeUnknown
	}
	return ""
}

// classifyHostIPv4 considers every address reported for one MAC. Upstream
// evidence outranks unknown, which outranks local, so DHCP/hint ordering cannot
// authorize a policy for an identity also seen on the router's upstream side.
func classifyHostIPv4(snapshot collector.Snapshot, addresses []string) (string, string) {
	selected, scope, rank := "", store.ScopeUnknown, 0
	for _, address := range addresses {
		candidate := snapshot.Scope(address)
		candidateRank := 2
		if candidate == collector.ScopeLocal {
			candidateRank = 1
		} else if candidate == collector.ScopeUpstream {
			candidateRank = 3
		}
		if candidateRank > rank {
			selected, scope, rank = address, candidate, candidateRank
		}
	}
	return selected, scope
}

// liveClients reports the associated-station count of the device's newest
// successful poll, from the same vitals entry Devices shows, so a failed poll,
// a pause or an apply that withdrew it there withdraws it here too.
//
// Kept in memory rather than read back from the rollups: this is a question
// about right now, and the rollups only exist after the five-minute flush.
// Reading them made a freshly started controller answer "unknown" for five
// minutes while it was polling successfully the whole time — which is exactly
// the confusion between "could not find out" and "have not written it down"
// that the three-state rule exists to prevent.
func (d *Daemon) liveClients(deviceID int64) (int, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.lastVitals[deviceID]
	if !ok || v.Clients == nil {
		return 0, false
	}
	return *v.Clients, true
}

// liveStationRecord is one device's last station set, whether the AP reads
// behind it were complete, and when it was stored. An incomplete record keeps
// the positive sightings the answering BSSes made: never an answer to "who is
// associated", but proof that a MAC was seen there, which the API needs to
// call a client ambiguous. The time is the controller's wall clock at receipt,
// the clock liveStations ages it by, not the snapshot's own timestamp.
type liveStationRecord struct {
	set      collector.LiveStationSet
	complete bool
	at       time.Time
}

// liveStationMaxAge is how long a station set stays evidence once no poll has
// replaced it: the API's online window (clientActiveWindow), so a sighting is
// not used for attribution or ambiguity after the presence it rests on has
// lapsed. A device that keeps failing stops vouching for, or competing with,
// another device's fresh association.
const liveStationMaxAge = 15 * time.Minute

// recordLiveStations stores which clients the last poll saw associated, so the
// clients grid can answer "which AP is this on" from the baseline rate rather
// than waiting for a focused poll and a five-minute rollup flush.
func (d *Daemon) recordLiveStations(s collector.Snapshot) {
	m, complete := s.LiveStations()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastStations == nil {
		d.lastStations = map[int64]liveStationRecord{}
	}
	d.lastStations[s.DeviceID] = liveStationRecord{set: m, complete: complete, at: time.Now()}
}

// withdrawRadioEvidence ends the client claims of a device's last poll: each
// cached association's band, and the client total and per-radio split in its
// vitals. Called when a poll fails (the cache is not replaced, so its claims
// would outlive the evidence, and a device stays online for two intervals
// after its last good poll, so the face would show them as current) and when
// an apply reconfigures the radios (the next poll re-reads them). Associations
// stay, and each band keeps its value with its expiry ended, so the API
// reports it as expired rather than unjoined. The set is replaced, not edited:
// readers hold the old map unlocked.
func (d *Daemon) withdrawRadioEvidence(deviceID int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if v, ok := d.lastVitals[deviceID]; ok {
		v.Clients, v.RadioClients = nil, nil
		d.lastVitals[deviceID] = v
	}
	rec, ok := d.lastStations[deviceID]
	if !ok || rec.set == nil {
		return
	}
	set := make(collector.LiveStationSet, len(rec.set))
	for mac, sightings := range rec.set {
		withdrawn := make([]collector.LiveStation, len(sightings))
		for i, st := range sightings {
			st.BandUntil = time.Time{}
			withdrawn[i] = st
		}
		set[mac] = withdrawn
	}
	rec.set = set
	d.lastStations[deviceID] = rec
}

// forgetLiveStations drops a device's station set, client total and per-radio
// split: a paused device is not polled, so what it last saw is evidence of
// nothing, neither of an association nor against another device's. Resuming
// keeps last_seen, so counts left in the vitals would read as current on the
// face until the first resumed poll. For the same reason every presence
// source it read is marked failed now: what it saw is kept, but it vouches for
// nothing, present or gone, until a resumed poll reads that source again.
func (d *Daemon) forgetLiveStations(deviceID int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.lastStations, deviceID)
	if v, ok := d.lastVitals[deviceID]; ok {
		v.Clients, v.RadioClients = nil, nil
		d.lastVitals[deviceID] = v
	}
	d.withdrawCPULocked(deviceID, "the device is paused, so there is no current CPU reading")
	d.withdrawTempLocked(deviceID, "the device is paused, so there is no current temperature")
	if state := d.lastPresence[deviceID]; state != nil {
		state.markFailed(time.Now().Unix())
	}
}

// withdrawCPU replaces a device's last CPU reading in its vitals with a
// settling one carrying reason. The collector has dropped its baseline, so
// the figure from the last good poll would otherwise read as current on the
// face and in the panel while the device still counts as online. A device
// whose read was unavailable stays unavailable: that reason still holds.
func (d *Daemon) withdrawCPU(deviceID int64, reason string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.withdrawCPULocked(deviceID, reason)
}

func (d *Daemon) withdrawCPULocked(deviceID int64, reason string) {
	v, ok := d.lastVitals[deviceID]
	if !ok || v.CPU.State == collector.CPUUnavailable || v.CPU.State == collector.CPUNotRead {
		return
	}
	v.CPU = collector.CPUReading{State: collector.CPUSettling, Reason: reason}
	d.lastVitals[deviceID] = v
}

// withdrawTemp replaces a measured temperature in a device's vitals with an
// unavailable one carrying reason, so the last good poll's figure does not
// read as current after a failed poll or a pause.
func (d *Daemon) withdrawTemp(deviceID int64, reason string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.withdrawTempLocked(deviceID, reason)
}

func (d *Daemon) withdrawTempLocked(deviceID int64, reason string) {
	v, ok := d.lastVitals[deviceID]
	if !ok || v.Temp.State == collector.TempUnavailable || v.Temp.State == collector.TempNotRead {
		return
	}
	v.Temp = collector.TempReading{State: collector.TempUnavailable, Reason: reason}
	d.lastVitals[deviceID] = v
}

// liveStations reports the last poll's associated stations for one device and
// whether that poll's AP reads were complete. No poll yet, or none within
// liveStationMaxAge, is (nil, false).
func (d *Daemon) liveStations(deviceID int64) (collector.LiveStationSet, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rec, ok := d.lastStations[deviceID]
	if !ok || time.Since(rec.at) >= liveStationMaxAge {
		return nil, false
	}
	return rec.set, rec.complete
}

// recordLivePresence retains the last proof per MAC, not the last time an
// inventory source repeated the MAC. The retention bound matches the durable
// client inventory, so randomized addresses cannot grow this map forever.
func (d *Daemon) recordLivePresence(s collector.Snapshot) {
	observations := s.ClientPresenceObservations()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastPresence == nil {
		d.lastPresence = map[int64]*clientPresenceCache{}
	}
	state := d.lastPresence[s.DeviceID]
	if state == nil {
		state = &clientPresenceCache{
			sources: map[string]collector.ClientPresence{}, seenBy: map[string]collector.ClientPresence{},
			answered: map[string]int64{}, failed: map[string]int64{}, recovered: map[string]int64{},
		}
	}
	at := s.At.Unix()
	cutoff := s.At.Add(-telemetry.DefaultClientTTL).Unix()
	for source, clients := range state.sources {
		for mac, at := range clients {
			if at < cutoff {
				delete(clients, mac)
			}
		}
		if len(clients) == 0 {
			delete(state.sources, source)
		}
	}
	for source, seen := range state.seenBy {
		for mac, at := range seen {
			if at < cutoff {
				delete(seen, mac)
			}
		}
		if len(seen) == 0 {
			delete(state.seenBy, source)
		}
	}
	for _, observation := range observations {
		clients := make(collector.ClientPresence, len(observation.Clients))
		seen := state.seenBy[observation.Source]
		if seen == nil {
			seen = collector.ClientPresence{}
			state.seenBy[observation.Source] = seen
		}
		for mac, at := range observation.Clients {
			clients[mac] = at
			if at > seen[mac] {
				seen[mac] = at
			}
		}
		// Replacement is load-bearing: a successful known-empty source clears
		// its previous current set. Failed/unasked sources emit no observation
		// and retain their timestamp until the API freshness window expires.
		state.sources[observation.Source] = clients
		// The first answer after a failure is where a witness's proof of
		// absence starts again (the hold restarts from it).
		if failed := state.failed[observation.Source]; failed > 0 && failed >= state.answered[observation.Source] {
			state.recovered[observation.Source] = at
		}
		state.answered[observation.Source] = at
	}
	// A presence source that was read and did not answer is a failed read,
	// not a source nobody asked: the topology sources say so, and the
	// association list, read on every poll, failed when a device that
	// answered it before gives no complete list now.
	for _, source := range s.Topology.Sources {
		if presenceSource(source.Source) && source.State != model.TopologySourceObserved && source.State != model.TopologySourceEmpty {
			state.failed[source.Source] = max(at, state.answered[source.Source])
		}
	}
	if _, before := state.answered[topology.SourceAssociations]; before && state.answered[topology.SourceAssociations] != at {
		state.failed[topology.SourceAssociations] = max(at, state.answered[topology.SourceAssociations])
	}
	d.lastPresence[s.DeviceID] = state
}

func presenceSource(source string) bool {
	return source == topology.SourceAssociations || source == topology.SourceNeighbors(4) ||
		source == topology.SourceNeighbors(6) || source == topology.SourceBridgeFDB
}

// recordPresenceFailure marks every presence source of a device that did not
// answer a poll as failed at that time; what it proved before is kept.
func (d *Daemon) recordPresenceFailure(deviceID int64, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if state := d.lastPresence[deviceID]; state != nil {
		state.markFailed(at.Unix())
	}
}

// markFailed fails every source the device answered before, at at or, when
// the clock has stepped back, at that source's last answer: a failure is
// never ordered before the answer it follows.
func (state *clientPresenceCache) markFailed(at int64) {
	for source, answered := range state.answered {
		state.failed[source] = max(at, answered)
	}
}

func (d *Daemon) livePresence(deviceID int64) (collector.ClientPresenceState, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state, ok := d.lastPresence[deviceID]
	if !ok {
		return collector.ClientPresenceState{}, false
	}
	out := collector.ClientPresenceState{
		Active: collector.ClientPresence{}, LastSeen: collector.ClientPresence{},
	}
	for _, clients := range state.sources {
		for mac, at := range clients {
			if at > out.Active[mac] {
				out.Active[mac] = at
			}
		}
	}
	for _, seen := range state.seenBy {
		for mac, at := range seen {
			if at > out.LastSeen[mac] {
				out.LastSeen[mac] = at
			}
		}
	}
	return out, true
}

// clientSightings is what each presence source of one device knows about
// one MAC: a source is listed when it ever proved the MAC. False when the
// device has no presence state since the controller started.
func (d *Daemon) clientSightings(deviceID int64, mac string) ([]collector.ClientSighting, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state, ok := d.lastPresence[deviceID]
	if !ok {
		return nil, false
	}
	var out []collector.ClientSighting
	for source, seen := range state.seenBy {
		if at, ok := seen[mac]; ok {
			out = append(out, collector.ClientSighting{Source: source, Seen: at, Current: state.sources[source][mac],
				Answered: state.answered[source], Failed: state.failed[source], Recovered: state.recovered[source]})
		}
	}
	return out, true
}

// recordLiveVitals keeps what the newest successful poll measured. A failed
// snapshot carries none of it and is ignored, so the entry always describes a
// poll that happened, and its At says when.
func (d *Daemon) recordLiveVitals(s collector.Snapshot) {
	if !s.OK() {
		return
	}
	v := api.DeviceVitals{At: s.At, CPU: s.CPU, Temp: s.Temp}
	if !s.UptimeUnknown {
		v.UptimeSeconds = &s.Uptime
	}
	if !s.LoadUnknown[0] {
		v.Load1 = &s.Load[0]
	}
	if pct, ok := memoryPercent(s.Memory); ok {
		v.MemPct = &pct
	}
	if n, ok := s.ClientCount(); ok {
		v.Clients = &n
	}
	if radios, ok := s.RadioClients(); ok {
		v.RadioClients, v.RadioClientsUntil = radios, s.RadioClientsUntil()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastVitals == nil {
		d.lastVitals = map[int64]api.DeviceVitals{}
	}
	d.lastVitals[s.DeviceID] = v
}

// liveVitals reports the vitals of the device's last successful poll. False
// means none has succeeded since the controller started.
func (d *Daemon) liveVitals(deviceID int64) (api.DeviceVitals, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.lastVitals[deviceID]
	return v, ok
}

// memoryPercent is the share of memory in use. False when the device reported
// no total, which is "unknown", not 0%.
func memoryPercent(m collector.Memory) (float64, bool) {
	if m.Total <= 0 {
		return 0, false
	}
	return float64(m.Used()) * 100 / float64(m.Total), true
}

// publishLive pushes a completed poll to any browser watching this device.
//
// It sends what a screen shows rather than the whole snapshot: the raw poll
// carries interface counters and station byte totals, which are inputs to
// derived series and meaningless on their own. Sending them would invite a
// client to do the derivation itself, differently, and DEVICE-BUDGET §4.3 is
// clear that derivation happens in one place.
func (d *Daemon) publishLive(s collector.Snapshot) {
	d.mu.Lock()
	api := d.api
	d.mu.Unlock()
	if api == nil || api.Hub == nil {
		return
	}
	if !s.OK() {
		api.Hub.Publish(s.DeviceID, map[string]any{
			"type": "device.unreachable", "device_id": s.DeviceID,
			"ts": s.At.Unix(), "error": s.Err.Error(),
		})
		// Every inventory, not only a watching panel, still shows the last
		// poll's figures (CPU among them) as current until it re-reads.
		api.Hub.Broadcast(map[string]any{"type": "fleet.changed", "device_id": s.DeviceID})
		return
	}

	aps := make([]map[string]any, 0, len(s.APs))
	for _, ap := range s.APs {
		e := map[string]any{"iface": ap.Iface, "ssid": ap.SSID,
			"channel": ap.Channel, "freq": ap.Freq}
		// nil, not zero: "we could not ask" and "nobody is connected" are
		// different answers, and JSON null is how that survives the wire.
		e["clients"] = ap.Clients
		if ap.Airtime != nil {
			e["airtime_pct"] = ap.Airtime.UtilizationPercent()
		}
		aps = append(aps, e)
	}
	stations := make([]map[string]any, 0, len(s.Stations))
	for _, st := range s.Stations {
		var signal *int
		if st.SignalKnown || (!st.PresenceKnown && st.Signal != 0) {
			value := st.Signal
			signal = &value
		}
		var rx, tx *int64
		if st.RX.RateKnown || !st.PresenceKnown {
			value := st.RX.Rate
			rx = &value
		}
		if st.TX.RateKnown || !st.PresenceKnown {
			value := st.TX.Rate
			tx = &value
		}
		stations = append(stations, map[string]any{
			"mac": st.MAC, "iface": st.Iface, "signal": signal,
			"rx_kbit": rx, "tx_kbit": tx,
			"connected_seconds": st.ConnectedTime,
		})
	}
	// Unknown goes out as null, never as 0.
	var uptime, load1 any
	if !s.UptimeUnknown {
		uptime = s.Uptime
	}
	if !s.LoadUnknown[0] {
		load1 = s.Load[0]
	}
	clients, clientsKnown := s.ClientCount()
	msg := map[string]any{
		"type": "stats", "device_id": s.DeviceID, "ts": s.At.Unix(),
		"tier": string(s.Tier), "uptime": uptime, "load1": load1,
		"poll_ms": s.Duration.Milliseconds(),
		"aps":     aps, "stations": stations,
		"degraded": len(s.Degraded),
	}
	if pct, ok := memoryPercent(s.Memory); ok {
		msg["mem_pct"] = pct
	}
	// CPU: a figure only when this poll's /proc/stat reading was compared
	// with the previous one; otherwise null, with the state and reason.
	msg["cpu_pct"], msg["cpu_state"], msg["cpu_reason"] = nil, string(s.CPU.State), s.CPU.Reason
	if pct, ok := s.CPU.Measured(); ok {
		msg["cpu_pct"] = pct
		cores := make([]map[string]any, len(s.CPU.Cores))
		for i, c := range s.CPU.Cores {
			cores[i] = map[string]any{"name": c.Name, "pct": nil}
			if c.Known {
				cores[i]["pct"] = c.Pct
			}
		}
		msg["cpu_cores"] = cores
	}
	// Temperature: the hottest valid zone in °C, or null with the state and
	// reason. A poll that did not read it sends no temp fields at all.
	if s.Temp.State != collector.TempNotRead {
		msg["temp_c"], msg["temp_state"], msg["temp_reason"] = nil, string(s.Temp.State), s.Temp.Reason
		if c, ok := s.Temp.Measured(); ok {
			msg["temp_c"], msg["temp_sensor"] = c, s.Temp.Sensor
		}
	}
	if clientsKnown {
		msg["clients"] = clients
	} else {
		msg["clients"] = nil
	}
	api.Hub.Publish(s.DeviceID, msg)
}
