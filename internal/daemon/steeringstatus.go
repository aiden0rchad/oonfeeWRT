package daemon

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
)

// usteer status per access point (Phase 35, read-only under D36). The poll
// reads usteer's two node dumps on routers whose controller access grants
// them (see collector/steering.go); this keeps the last reading and says,
// for every access point, what is known and why the rest is not.

// steeringStaleAfter is how old a held reading may be before it is marked
// stale: two missed read intervals plus the longest backed-off poll interval.
const steeringStaleAfter = 2*collector.SteeringReadInterval + collector.DefaultMaxInterval

type steeringReading struct {
	read collector.SteeringRead
	at   time.Time
}

type steeringStore struct {
	mu   sync.Mutex
	byID map[int64]steeringReading
}

// put keeps a poll's reading. A poll that did not carry the reads leaves the
// last one in place; one that carried them replaces it whatever they said,
// so a failed read is shown as failed rather than covered by an older one.
func (m *steeringStore) put(s collector.Snapshot) {
	if s.Steering == nil || !s.OK() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byID == nil {
		m.byID = map[int64]steeringReading{}
	}
	m.byID[s.DeviceID] = steeringReading{read: *s.Steering, at: s.At}
}

func (m *steeringStore) get(deviceID int64) (steeringReading, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.byID[deviceID]
	return r, ok
}

func (m *steeringStore) forget(deviceID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byID, deviceID)
}

const (
	steeringRunning      = "running"
	steeringPartial      = "partial"
	steeringNotRunning   = "not_running"
	steeringUnreadable   = "unreadable"
	steeringWaiting      = "waiting"
	steeringAccessNeeded = "access_needed"
	steeringMonitorOnly  = "monitor_only"
	steeringPaused       = "paused"
	steeringUnknown      = "unknown"
)

// SteeringStatusReport is usteer's status on every adopted access point.
//
// Reads nothing from any device.
func (d *Daemon) SteeringStatusReport(ctx context.Context) (*api.SteeringStatusResult, error) {
	devices, err := d.Store.Devices(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := &api.SteeringStatusResult{
		Devices:         []api.SteeringDevice{},
		IntervalSeconds: int(collector.SteeringReadInterval / time.Second),
	}
	for _, dev := range devices {
		if !dev.Adopted() || !deviceFunctions(dev).Wireless() {
			continue
		}
		row := api.SteeringDevice{DeviceID: dev.ID, DeviceName: dev.Name}
		switch {
		case dev.ManagementModeError != "":
			row.State, row.Reason = steeringUnknown, dev.ManagementModeError
		case dev.FunctionError != "":
			row.State, row.Reason = steeringUnknown, dev.FunctionError
		case !dev.Configurable():
			row.State = steeringMonitorOnly
			row.Reason = "Monitor-only devices are excluded: their read-only access does not include usteer."
		default:
			if caps, err := deviceCaps(dev); err != nil {
				row.State = steeringUnknown
				row.Reason = "The stored capability record cannot be read: " + err.Error()
			} else if st := caps.State(capability.FeatSteeringRead); st == capability.NotObservable {
				row.State = steeringAccessNeeded
				row.Reason = "This router's controller access does not include the usteer read yet. Use " +
					"\"Review or refresh controller access payload\" on the device's panel to add it. Until " +
					"then the controller does not know whether usteer is installed."
			} else if st != capability.Present {
				row.State = steeringUnknown
				row.Reason = "The controller has not checked whether its access includes the usteer read: the " +
					"device was last probed before this check existed, or the check failed. Re-probing the device " +
					"checks; if the access lacks the read, refresh controller access."
			} else {
				r, ok := d.steering.get(dev.ID)
				readingRow(&row, r, ok, dev.Paused(), now)
			}
		}
		out.Devices = append(out.Devices, row)
	}
	sort.SliceStable(out.Devices, func(i, j int) bool {
		if out.Devices[i].DeviceName != out.Devices[j].DeviceName {
			return out.Devices[i].DeviceName < out.Devices[j].DeviceName
		}
		return out.Devices[i].DeviceID < out.Devices[j].DeviceID
	})
	return out, nil
}

func readingRow(row *api.SteeringDevice, r steeringReading, ok, paused bool, now time.Time) {
	row.Paused = paused
	if !ok {
		if paused {
			row.State = steeringPaused
			row.Reason = "Polling of this router is paused, so usteer has not been read."
			return
		}
		row.State = steeringWaiting
		row.Reason = fmt.Sprintf("Not read yet. The controller reads usteer every %d minutes.",
			int(collector.SteeringReadInterval/time.Minute))
		return
	}
	at := r.at.Unix()
	row.ReadAt = &at
	row.Stale = now.Sub(r.at) > steeringStaleAfter
	local, remote := r.read.Local, r.read.Remote
	if local.Answered() {
		row.Local = steeringNodes(local.Nodes, false)
	} else if local.Asked && !r.read.NotRunning() {
		row.LocalNote = partFailure(local)
	}
	if remote.Answered() {
		row.Remote = steeringNodes(remote.Nodes, true)
	} else if remote.Asked && !r.read.NotRunning() {
		row.RemoteNote = partFailure(remote)
	}
	switch {
	case r.read.NotRunning():
		row.State = steeringNotRunning
		row.Reason = "usteer is not running on this router: it has no usteer service to ask. It may not be " +
			"installed, or it is installed and stopped. The controller does not install or start it."
	case local.Answered() && remote.Answered():
		row.State = steeringRunning
		row.Reason = "usteer answered both reads."
	case local.Answered():
		row.State = steeringPartial
		row.Reason = "usteer listed this router's access points, but its list of peer access points could not " +
			"be read (" + partFailure(remote) + "). Roam counts are kept on peers, so none can be shown."
	case remote.Answered():
		row.State = steeringPartial
		row.Reason = "usteer listed its peer access points, but this router's own could not be read (" +
			partFailure(local) + ")."
	default:
		row.State = steeringUnreadable
		row.Reason = "Neither usteer read answered: this router's access points (" + partFailure(local) +
			"), peers (" + partFailure(remote) + ")."
	}
	if paused {
		row.Reason += " Polling of this router is paused, so this is the last reading taken."
	}
}

// partFailure says why one read did not answer, in the controller's words.
func partFailure(p collector.SteeringPart) string {
	switch {
	case p.NotRegistered:
		return "usteer was not running at that moment"
	case p.Cause == collector.CausePermission:
		return "access denied"
	case p.Cause == collector.CauseDecode:
		return "the reply could not be read"
	case p.Cause == collector.CauseTransport:
		return "no answer in time"
	case p.Err != "":
		return "the router refused or failed it"
	}
	return "not asked"
}

func steeringNodes(in []collector.SteeringNode, remote bool) []api.SteeringNode {
	out := make([]api.SteeringNode, 0, len(in))
	for _, n := range in {
		row := api.SteeringNode{
			Name: n.Name, Peer: n.Peer, Iface: n.Iface, BSSID: n.BSSID, SSID: n.SSID,
			FreqMHz: n.FreqMHz, Clients: n.Assoc, LoadPct: n.LoadPct,
		}
		if band, ok := model.BandForFrequency(int(n.FreqMHz)); ok {
			row.Band = string(band)
		}
		if n.MaxAssoc != 0 {
			v := n.MaxAssoc
			row.MaxClients = &v
		}
		if n.NoiseDBm != 0 {
			v := n.NoiseDBm
			row.NoiseDBm = &v
		}
		if remote {
			in, outRoams := n.RoamsIn, n.RoamsOut
			row.RoamsIn, row.RoamsOut = &in, &outRoams
		}
		out = append(out, row)
	}
	return out
}
