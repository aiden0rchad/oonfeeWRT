package daemon

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/radio"
	"github.com/aiden0rchad/oonfeewrt/internal/updates"
)

// routes builds the HTTP surface: the health endpoint the orchestrator polls,
// and the Phase 1 API under /api/v1.
func (d *Daemon) routes() (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", d.healthz)

	d.api = api.New(d.Store, fleetAdapter{d}, d, d.Log)
	d.api.Keys = d.Keys
	d.api.WireGuard = d
	d.api.Alerts.RuleChanged = func(deviceID int64, condition string) {
		if condition == alerts.WireGuardStale {
			d.wireGuard.ruleChanged(deviceID)
		}
	}
	d.api.RestoreOwnerInstanceID = d.restoreOwnerInstanceID
	d.api.RequestRestart = d.RequestRestoreRestart
	d.api.RouterWriteSuppression = d.RouterWriteSuppression()
	d.api.ResumeRouterWrites = d.ResumeRouterWrites
	d.api.RouterWritesResumed = d.startNeighbourAfterResume
	// Set rather than passed to New: discovery is optional to the API — it
	// serves the fleet perfectly well without one — and growing the constructor
	// for every optional collaborator is how a constructor becomes a config
	// struct nobody reads.
	d.api.Scan = d
	d.api.Provision = d
	d.api.Reprobe = d
	// Wrapped rather than passed directly so a manual run is remembered too.
	// Otherwise pressing "Distribute now" and reloading would show nothing,
	// which is the defect this exists to fix wearing a different hat.
	d.api.Neighbours = func(ctx context.Context) (*api.NeighbourResult, error) {
		res, err := d.DistributeNeighbours(ctx)
		d.rememberNeighbourRun(res, err)
		return res, err
	}
	d.api.LastNeighbours = d.LastNeighbourRun
	d.api.MeshHealth = d.MeshHealthReport
	d.api.RoamingStatus = d.RoamingStatusReport
	d.api.SteeringStatus = d.SteeringStatusReport
	d.api.SwitchPorts = d.SwitchPortsReport
	d.api.PortVLANs = d.PortVLANsReport
	d.api.WireGuardPeers = d.WireGuardPeersReport
	d.api.WireGuardTunnels = d.WireGuardTunnelsReport
	d.api.OnAir = d.OnAirReport
	d.api.RadioScan = d
	d.api.DiagnosticsDir = filepath.Join(d.Config.DataDir, "diagnostics")
	d.api.BackupsDir = filepath.Join(d.Config.DataDir, "backups")
	d.api.RestoresDir = filepath.Join(d.Config.DataDir, "restores")
	d.api.ControllerVersion = d.Config.Version
	d.api.ControllerInstallKind = d.Config.InstallKind
	d.api.UpdateChecker = updates.NewCheckerForSource(d.Config.UpdateSource)
	if d.Config.InstallKind == "binary" {
		d.api.UpdateInstaller = updates.NewInstaller(d.Config.UpdateSource, d.Config.ReleaseSigningKey,
			d.Config.InstallKind, d.Config.Version, d.Config.DataDir, d.Config.PassphraseFile)
		d.api.RequestUpdateHandoff = d.RequestUpdateHandoff
	}
	d.api.ControllerStartedAt = d.startedAt
	if d.controllerLog != nil {
		d.api.ControllerLogTail = d.controllerLog.Tail
	}
	if err := d.api.InitDiagnostics(); err != nil {
		d.api.CloseJobs(0)
		return nil, err
	}
	if err := d.api.InitBackups(); err != nil {
		d.api.CloseJobs(0)
		return nil, err
	}
	if err := d.api.InitRestores(); err != nil {
		d.api.CloseJobs(0)
		return nil, err
	}
	d.api.TrustedProxies = d.Config.TrustedProxies
	// Only classifies tokens for rate limiting; the store decides validity.
	if d.Store != nil {
		tokenCtx, cancelTokens := context.WithTimeout(context.Background(), 10*time.Second)
		err := d.api.LoadAPITokens(tokenCtx)
		cancelTokens()
		if err != nil {
			d.Log.Warn("could not load API tokens for rate limiting; each is learned on its first request",
				"err", err)
		}
	}
	// Lets a poll-interval change take effect immediately: the collector holds
	// the interval in its target, so the row alone would not move until restart.
	d.api.Retrack = func(id int64) {
		dev, err := d.Store.DeviceByID(context.Background(), id)
		if err != nil {
			d.Log.Warn("could not re-register a device after a settings change",
				"device", id, "err", err)
			return
		}
		d.Track(dev)
	}
	d.api.Park = d.Park
	d.api.HoldForPause = d.livePause.holdForPause
	apiHandler := d.api.Routes()
	mux.Handle("/api/v1/", apiHandler)
	// The web app answers every address the controller does not otherwise
	// serve. /mcp answers through it too while assistant access is off (D29),
	// so an off /mcp looks exactly like any unserved address.
	app := http.NewServeMux()
	d.mountUI(app)
	d.api.MCPOff = app
	mux.Handle("/mcp", apiHandler)
	mux.Handle("/", app)
	return securityHeaders(d.trialGate(mux)), nil
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// fleetAdapter exposes the collector to the API without handing it the whole
// daemon. The API can then be tested against a stub rather than against a
// keyring, a listener and a router.
type fleetAdapter struct{ d *Daemon }

func (f fleetAdapter) Focus(deviceID int64) func() { return f.d.Focus(deviceID) }

func (f fleetAdapter) Tier(deviceID int64) (collector.Tier, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return "", false
	}
	return c.Tier(deviceID)
}

func (f fleetAdapter) Quiesced(deviceID int64) bool {
	c := f.d.collectorRef()
	return c != nil && c.Quiesced(deviceID)
}

func (f fleetAdapter) RouterClocks() []collector.RouterClock {
	c := f.d.collectorRef()
	if c == nil {
		return []collector.RouterClock{}
	}
	return c.RouterClocks()
}

func (f fleetAdapter) Broadcasting(deviceID int64) ([]collector.AP, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return nil, false
	}
	return c.Broadcasting(deviceID)
}

func (f fleetAdapter) BroadcastingNow(deviceID int64) ([]collector.AP, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return nil, false
	}
	return c.BroadcastingNow(deviceID)
}

func (f fleetAdapter) IfaceSections(deviceID int64) (map[string]string, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return nil, false
	}
	return c.IfaceSections(deviceID)
}

func (f fleetAdapter) IfaceModes(deviceID int64) (map[string]string, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return nil, false
	}
	return c.IfaceModes(deviceID)
}

func (f fleetAdapter) Radios(deviceID int64) ([]radio.LiveState, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return nil, false
	}
	return c.Radios(deviceID)
}

func (f fleetAdapter) RadioStatus(deviceID int64) (radio.CollectionStatus, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return radio.CollectionStatus{}, false
	}
	return c.RadioStatus(deviceID)
}

func (f fleetAdapter) LiveClients(deviceID int64) (int, bool) {
	return f.d.liveClients(deviceID)
}

func (f fleetAdapter) Vitals(deviceID int64) (api.DeviceVitals, bool) {
	return f.d.liveVitals(deviceID)
}

func (f fleetAdapter) LiveStations(deviceID int64) (collector.LiveStationSet, bool) {
	return f.d.liveStations(deviceID)
}

func (f fleetAdapter) LivePresence(deviceID int64) (collector.ClientPresenceState, bool) {
	return f.d.livePresence(deviceID)
}

func (f fleetAdapter) ClientSightings(deviceID int64, mac string) ([]collector.ClientSighting, bool) {
	return f.d.clientSightings(deviceID, mac)
}

func (f fleetAdapter) Degraded(deviceID int64) ([]collector.Degradation, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return nil, false
	}
	return c.Degraded(deviceID)
}

func (f fleetAdapter) Overhead(deviceID int64) (collector.Overhead, bool) {
	c := f.d.collectorRef()
	if c == nil {
		return collector.Overhead{}, false
	}
	return c.Overhead(deviceID)
}

// healthz reports liveness: unauthenticated, and it says nothing about the
// fleet.
//
// Both properties are deliberate. It is unauthenticated because a health check
// that needs a credential is one more thing that can fail for reasons unrelated
// to health, and it reveals nothing — which is why it must stay that way. It
// reports only this process, not device reachability: a controller that marks
// itself unhealthy because a router is offline gets restarted by its supervisor,
// which fixes nothing and loses the poll history that would have explained it.
func (d *Daemon) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if d.updateTrial.Load() {
		w.Header().Set(updates.TrialHeader, d.Config.UpdateTrialID)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
