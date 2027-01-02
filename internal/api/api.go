// Package api is the controller's HTTP surface: REST under /api/v1, session
// cookie auth, and the read-only fleet view that Phase 1 exists to deliver.
//
// Two things it deliberately does not do.
//
// It does not compute in handlers. Everything a screen shows is either a row
// the collector already wrote or a rollup the maintenance tick already
// aggregated, so a slow query is a schema problem rather than something to be
// cached around later.
//
// It does not invent numbers. Where the device could not answer — a client
// count that was denied, a noise floor the driver cannot be trusted for — the
// JSON carries null and says why in a sibling field, rather than a zero that a
// chart will draw as a fact.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/diagnostics"
	"github.com/aiden0rchad/oonfeewrt/internal/firmware"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/mqttpub"
	"github.com/aiden0rchad/oonfeewrt/internal/restoreswap"
	"github.com/aiden0rchad/oonfeewrt/internal/secrets"
	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/updates"
)

// Fleet is what the API needs from the daemon. An interface rather than the
// daemon itself, so the API can be tested without a keyring, a listener and a
// device — and so the dependency runs one way.
type Fleet interface {
	// Focus raises a device to the focused poll rate for as long as a screen is
	// showing it. The returned function releases it and is safe to call twice.
	Focus(deviceID int64) func()
	// Tier reports how a device is currently polled, for the Management
	// Overhead readout.
	Tier(deviceID int64) (collector.Tier, bool)
	// Quiesced reports polling suspended for an apply.
	Quiesced(deviceID int64) bool

	// Overhead reports what the controller is costing this device.
	Overhead(deviceID int64) (collector.Overhead, bool)

	// Degraded reports what the last poll of this device could not read.
	// Standing limitations rather than events — see collector.Degraded.
	Degraded(deviceID int64) ([]collector.Degradation, bool)

	// Broadcasting reports every BSS the last poll saw on a device, including
	// ones this controller does not manage.
	Broadcasting(deviceID int64) ([]collector.AP, bool)

	// BroadcastingNow is Broadcasting only if the latest finished poll
	// succeeded and read the BSS inventory; false otherwise.
	BroadcastingNow(deviceID int64) ([]collector.AP, bool)

	// IfaceSections maps a device's wireless interfaces to the UCI section that
	// created each. False means no poll has read it — never "none have one".
	IfaceSections(deviceID int64) (map[string]string, bool)

	// IfaceModes is each wireless interface's configured mode. False means no
	// poll has read it, never "they are all APs".
	IfaceModes(deviceID int64) (map[string]string, bool)

	// LiveClients reports the most recent associated-station count for a
	// device, and whether it is known at all.
	//
	// From the last poll, not from the rollup table. "How many clients are
	// connected" is a question about now, and the rollups only exist after the
	// five-minute flush — asking them made a freshly started controller report
	// "unknown" for five minutes while it was polling successfully the whole
	// time. Unknown must mean we could not find out, not that we have not
	// written it down yet.
	LiveClients(deviceID int64) (int, bool)

	// Vitals reports what the newest SUCCESSFUL poll of a device measured:
	// uptime, 1-minute load, memory use and client count, with the poll's time.
	// False means no poll has succeeded since the controller started. A failed
	// poll neither clears nor replaces it, so the time says how old it is.
	Vitals(deviceID int64) (DeviceVitals, bool)

	// LiveStations is every BSS association the last poll saw on a device,
	// grouped by lower-case MAC. Multiple observations for one MAC are retained
	// because choosing one would invent an AP during a roam or stale driver read.
	//
	// From hostapd's get_clients, which runs at the BASELINE rate and already
	// carries every MAC and its RSSI — the collector used to keep only the
	// count. False means the read was incomplete, never "nobody is
	// associated"; the set then holds only the sightings the answering BSSes
	// made, which prove a MAC was there but not that it was nowhere else.
	LiveStations(deviceID int64) (collector.LiveStationSet, bool)

	// LivePresence is the latest authoritative reachability proof per client
	// MAC. Inventory-only host hints and DHCP leases are never included.
	LivePresence(deviceID int64) (collector.ClientPresenceState, bool)

	// ClientSightings is what each presence source of a device knows about one
	// lower-case MAC, from the same proofs as LivePresence: a source is listed
	// once it has proved the MAC. False means the device has no presence state
	// since the controller started. Read from memory; no router is asked.
	ClientSightings(deviceID int64, mac string) ([]collector.ClientSighting, bool)
}

// Server serves /api/v1.
type Server struct {
	Store *store.DB
	// Keys produces domain-separated request bindings. Apply idempotency
	// records never persist a preview token or an unkeyed verifier for one.
	Keys   *secrets.Keeper
	Fleet  Fleet
	Enroll Enroller
	Scan   Scanner
	// Provision previews and applies the site model. Optional: the fleet view
	// works without it.
	Provision Provisioner
	// Reprobe re-runs the capability probe. Optional: without it the stored
	// record is whatever adoption found, which is the behaviour that made a
	// firmware upgrade leave a device permanently misdescribed.
	Reprobe Reprober
	// Neighbours distributes 802.11k neighbour lists across the fleet.
	// Optional: without it every AP still advertises that it answers neighbour
	// requests and still answers them with nothing, which is where this
	// project was before the endpoint existed.
	Neighbours func(context.Context) (*NeighbourResult, error)
	// LastNeighbours reports the most recent distribution without running one,
	// so the screen can show what the automatic cycle did rather than only what
	// a button press does. The bool is false when none has run since start —
	// which is a different answer from "nothing needed doing".
	LastNeighbours func() (*NeighbourResult, string, time.Time, bool)
	// MeshHealth reports what every configured backhaul is doing. Optional,
	// and free: it reads no device.
	MeshHealth func(context.Context) (*MeshHealthResult, error)
	// RoamingStatus compares desired, read-back and runtime 802.11r/k/v per
	// SSID. Optional, and free: it reads no device.
	RoamingStatus func(context.Context) (*RoamingStatusResult, error)
	// SteeringStatus reports what a usteer the owner installed is doing on
	// each access point. Optional, and free: it reads no device.
	SteeringStatus func(context.Context) (*SteeringStatusResult, error)
	// SwitchPorts reports one device's switch ports from the reads its polls
	// already took (Phase 28a). Optional, and free: it reads no device.
	// Returns ErrNoSuchDevice for an unknown id.
	SwitchPorts func(context.Context, int64) (*SwitchPortsResult, error)
	// PortVLANs reports, by port, one DSA switch's configured VLAN
	// membership from the held netifd status (Phase 41). Only the cable
	// check asks for it. Optional, and free: it reads no device; nil when
	// the device's ports were never read.
	PortVLANs func(context.Context, int64) (map[string]*PortVLANs, error)
	// WireGuardPeers reports one device's last polled WireGuard read with
	// each peer judged against its threshold (Phase 33). Optional, and free:
	// it reads no device. Returns ErrNoSuchDevice for an unknown id.
	WireGuardPeers func(context.Context, int64) (*WireGuardPeersResult, error)
	// WireGuardTunnels gives the held WireGuard reads, routes and interface
	// addresses of every adopted router, for the tunnel map (Phase 34).
	// Optional, and free: it reads no device.
	WireGuardTunnels func(context.Context) (*WireGuardTunnels, error)
	// OnAir verifies the fleet is transmitting what it claims, by making each
	// radio scan for the others. Optional, and deliberately not on any timer:
	// a scan takes a radio off-channel.
	OnAir func(context.Context) (*OnAirResult, error)
	// RadioScan runs one acknowledged, persisted RF scan. It is never called by
	// a GET or a timer because the selected serving radio leaves its channel.
	RadioScan RadioScanner
	// SpeedTests runs bounded HTTP tests from this controller process. It has no
	// Fleet reference and therefore cannot make a router management call.
	SpeedTests *speedtest.Manager
	// speedTestNetwork is how a test reaches the owner's own LibreSpeed
	// server; zero is the system resolver and dialer. Tests point it at a fake.
	speedTestNetwork speedtest.Network
	Alerts           *alerts.Manager
	// MCPOff answers /mcp while assistant access is off: the daemon passes the
	// handler that answers any address the controller does not serve, so an
	// off /mcp cannot be told from no /mcp. Nil answers 404.
	MCPOff          http.Handler
	FirmwareChecker FirmwareChecker
	UpdateChecker   UpdateChecker
	// UpdateInstaller is set for standalone binary installations: it decides
	// whether "Update now" is offered (a pinned signing key, a writable
	// executable folder, a newer release). RequestUpdateHandoff asks the daemon
	// to shut down and hand over to the verified new executable.
	UpdateInstaller      *updates.Installer
	RequestUpdateHandoff func() bool
	AdGuardChecker       AdGuardChecker
	// AdGuardHistory polls AdGuard Home's per-hour statistics on the owner's
	// schedule, which is off by default (D32). It has no Fleet reference, so
	// it cannot make a router call.
	AdGuardHistory *integrations.AdGuardHistoryPoller
	// SNMP reads the owner's SNMP targets. It has no Fleet reference, so it
	// cannot make a router call, and it never writes to a device.
	SNMP *integrations.SNMPPoller
	// MQTT publishes device state and alert transitions to the owner's
	// broker while publishing is on (D31). It has no Fleet reference, so it
	// cannot make a router call, and it never subscribes.
	MQTT      *mqttpub.Publisher
	WireGuard WireGuardReader
	// Diagnostics packages bounded stored evidence only. The directory and log
	// reader are supplied by the daemon; neither grants router access.
	DiagnosticsDir string
	// BackupsDir holds short-lived encrypted controller exports and their
	// private online-snapshot staging files. It never grants router access.
	BackupsDir string
	// RestoresDir holds encrypted uploads and disposable preview state only.
	// Preview never replaces the live database or contacts a router.
	RestoresDir string
	// RestoreOwnerInstanceID binds a pending restore intent to this opened
	// controller cycle. RequestRestart is signalled only after a successful
	// confirmation response has been written and flushed.
	RestoreOwnerInstanceID string
	RequestRestart         func()
	// RouterWriteSuppression is loaded by the daemon before Routes is built.
	// ResumeRouterWrites must durably remove that fence before returning nil.
	RouterWriteSuppression restoreswap.Suppression
	ResumeRouterWrites     func(context.Context, string) error
	RouterWritesResumed    func()
	ControllerVersion      string
	ControllerInstallKind  string
	ControllerStartedAt    time.Time
	ControllerLogTail      func(int) ([]byte, []string, error)
	Hub                    *Hub
	Log                    *slog.Logger
	// TrustedProxies are the peers allowed to state the client's scheme in
	// X-Forwarded-Proto. Only "https" from one of them counts as a secure
	// transport for API tokens, backups and restores; see secureTransport.
	TrustedProxies []netip.Prefix

	// Retrack re-registers a device with the collector after its polling
	// settings change, so an interval override takes effect without a restart.
	// Optional; without it the change lands in the database and applies on the
	// next start, which is worse but not wrong.
	Retrack func(deviceID int64)

	// Park takes a device out of the poll loop without sending it anything.
	// The pause calls it right after the pause commits, so taking the device
	// out never depends on reading the row back. Optional, like Retrack.
	Park func(deviceID int64)

	// HoldForPause is taken around a pause's commit and released right
	// after it, so a router call the daemon admits only after re-reading the
	// pause (the live WireGuard helper check) cannot start once the pause has
	// committed. Optional.
	HoldForPause func(deviceID int64) (release func())

	// Now is injectable for tests.
	Now func() time.Time
	// afterLoginPasswordVerified coordinates security-race tests. Production
	// servers leave it nil.
	afterLoginPasswordVerified func()

	sessions *sessions
	throttle *throttle
	// tokenFailures throttles invalid API tokens per client address, and
	// tokenRate bounds the request rate of each valid one. tokenKnown lets a
	// live token skip the address throttle.
	tokenFailures *throttle
	tokenRate     *tokenRateLimiter
	// mcpRate is the per-token call budget on /mcp (mcpCallBurst,
	// mcpCallRate). /mcp does not use tokenRate, so every refusal of a live
	// token's call is recorded.
	mcpRate *tokenRateLimiter
	// mcpInFlight bounds how many /mcp calls read a body or run at once.
	mcpInFlight chan struct{}
	// mcpPending bounds how many /mcp requests are between the setting check
	// and their answer, token lookup and call record included.
	mcpPending chan struct{}
	// mcpToolRan, when set (tests only), runs after a tool has built its
	// result and before the call's last checks.
	mcpToolRan func()
	// mcpFence orders answering on /mcp against turning access off: once
	// access was seen on, a request's mcpGate holds the read side from its
	// last check of the setting until its answer is flushed, and turning
	// access off holds the write side across its store write, so no answer
	// leaves after the change returns.
	mcpFence   sync.RWMutex
	tokenKnown *knownTokens
	// tokenLookups bounds concurrent lookups of unrecognised API tokens.
	tokenLookups chan struct{}
	// mqttTests admits one broker test at a time.
	mqttTests chan struct{}
	// mqttChange orders MQTT setting changes (lockMQTTChange): each holds
	// it from before its store write until the publisher has cut what the
	// change revoked, so no change, not even one that finds nothing to
	// change, is answered while an earlier change's old connection is still
	// open. It is released before the response is written, so a slow client
	// never holds up the next change.
	mqttChange chan struct{}
	// tokenInsecure spaces the audit rows of live tokens sent over plain HTTP.
	tokenInsecure *insecureTokenAudits
	// tokenFence orders API-token admission against revocation. Admission and
	// the router-write recheck hold the read side across their store read and
	// what they register; every change that revokes tokens holds the write
	// side from before its store write until it has cancelled the in-flight
	// principals. See fenceTokenRevocation.
	tokenFence sync.RWMutex

	// hashing bounds concurrent argon2id derivations; see hashSlots.
	hashing chan struct{}

	// dummyHash is verified against when an account does not exist, so the
	// unknown-username path costs the same as the known one.
	dummyHash string

	// siteMu covers read/merge/write HTTP mutations. Store.siteMu protects
	// persistence invariants, but a partial network handler reads before it
	// writes; two such requests could otherwise each merge against stale state
	// and silently discard the other's field.
	siteMu                     siteMutex
	topologyMu                 siteMutex
	requests                   *requestGate
	operations                 *operationGate
	instanceID                 string
	diagnostics                *diagnosticManager
	diagnosticGenerate         func(context.Context, string, diagnostics.Input) (diagnostics.Result, error)
	afterDiagnosticGenerated   func(string)
	backups                    *backupManager
	backupCreate               backupCreateFunc
	controllerUpdate           *controllerUpdateManager
	controllerUpdateOnce       sync.Once
	afterBackupSnapshot        func(string)
	afterBackupCreated         func(string)
	beforeBackupDownloadOpen   func(string)
	restores                   *restoreManager
	restoreInspect             restoreInspectFunc
	restorePrepare             restorePrepareFunc
	restoreCreateIntent        restoreCreateIntentFunc
	restoreAuditWrite          func(context.Context, store.Event) error
	restoreConfirmTimeout      time.Duration
	beforeRestoreUploadPublish func(string, string)
	afterRestoreUploadPublish  func()
	beforeRestorePreviewCheck  func(string)
	afterRestoreInspected      func(string)
	afterRestorePrepared       func()
	suppressionMu              sync.Mutex
	// clientWitnesses remembers which device sources last saw each client a
	// client_offline rule follows (client_offline.go).
	clientWitnesses witnessMemory
}

// New builds a Server.
func New(db *store.DB, fleet Fleet, enroll Enroller, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	instanceID, err := randomToken()
	if err != nil {
		panic("api: cannot generate controller instance identifier: " + err.Error())
	}
	srv := &Server{
		Store: db, Fleet: fleet, Enroll: enroll, Log: log, Now: time.Now,
		ControllerVersion: "dev", ControllerStartedAt: time.Now(),
		sessions:      newSessions(),
		throttle:      newThrottle(),
		tokenFailures: newThrottle(),
		tokenRate:     newTokenRateLimiter(apiTokenBurst, apiTokenRate),
		mcpRate:       newTokenRateLimiter(mcpCallBurst, mcpCallRate),
		mcpInFlight:   make(chan struct{}, mcpMaxInFlight),
		mcpPending:    make(chan struct{}, mcpMaxPending),
		tokenKnown:    newKnownTokens(),
		tokenLookups:  make(chan struct{}, apiTokenLookupSlots),
		tokenInsecure: &insecureTokenAudits{last: map[int64]time.Time{}},
		hashing:       make(chan struct{}, hashSlots),
		requests:      newRequestGate(),
		operations:    &operationGate{},
		mqttTests:     make(chan struct{}, 1),
		mqttChange:    make(chan struct{}, 1),
		instanceID:    instanceID,
	}
	srv.Hub = NewHub(fleet, log)
	srv.Alerts = alerts.New(db, srv.alertEvidence, func() alerts.Keeper {
		if srv.Keys == nil {
			return nil
		}
		return srv.Keys
	})
	srv.Alerts.Now = srv.now
	srv.FirmwareChecker = firmware.NewChecker()
	srv.UpdateChecker = updates.NewChecker()
	adguard := integrations.NewAdGuardChecker()
	srv.AdGuardChecker = adguard
	srv.AdGuardHistory = newAdGuardHistoryPoller(db, adguard, srv.now)
	srv.AdGuardHistory.Log = log
	srv.SNMP = newSNMPPoller(db, integrations.NewSNMPReader())
	srv.SNMP.Log = log
	srv.MQTT = mqttpub.New(log, func(ctx context.Context) (mqttpub.Setting, error) {
		setting, err := db.LoadMQTTSetting(ctx)
		return mqttpub.Setting{Config: setting.Config, Enabled: setting.Enabled, Revision: setting.Revision,
			Retained: setting.Retained, Discovery: setting.Discovery, DiscoveryPrefix: setting.DiscoveryPrefix,
			DiscoveryNode: setting.DiscoveryNode, DiscoveryRetainedPrefix: setting.DiscoveryRetainedPrefix,
			DiscoveryRetained: setting.DiscoveryRetained}, err
	}, srv.mqttDevices)
	srv.MQTT.WAN = srv.mqttWAN
	srv.MQTT.Retained = db.SetMQTTRetained
	srv.MQTT.DiscoveryRetained = db.SetMQTTDiscoveryRetained
	srv.MQTT.Now = srv.now
	// Taken and called under the alert manager's lock: the publisher only
	// queues, and only while publishing stays on under the same setting.
	srv.Alerts.Transitions = func() func([]alerts.Incident) {
		sink := srv.MQTT.AlertSink()
		if sink == nil {
			return nil
		}
		return func(incidents []alerts.Incident) { sink(mqttAlerts(incidents, srv.now())) }
	}
	runner, err := speedtest.NewHTTPRunner(speedtest.DefaultHTTPConfig())
	if err != nil {
		panic("api: invalid built-in speed-test configuration: " + err.Error())
	}
	srv.SpeedTests = speedtest.New(db, runner, func(ctx context.Context, event, severity string, job speedtest.Job) error {
		return db.LogEvent(ctx, store.Event{Category: "audit", Severity: severity,
			Event: event, Detail: map[string]any{
				"job_id": job.ID, "username": job.ActorUsername,
				"provider": job.Provider, "endpoint": job.Endpoint, "method": job.Method,
				"provenance": job.Provenance, "estimated_bytes": job.EstimatedBytes,
				"plan_id": job.PlanID, "state": job.State,
			}})
	}, log)
	// Each disclosure and each test reads the owner's provider (Phase 23).
	srv.SpeedTests.Runners = srv.speedTestRunner
	// A test created or finished never lands between a below-plan evaluation
	// reading the latest completed test and saving what it decided.
	srv.SpeedTests.Serialize = srv.Alerts.Exclusive
	// One derivation at startup, with the shipped parameters, so that verifying
	// an unknown username costs exactly what verifying a known one costs.
	h, err := secrets.HashPassword([]byte("oonfeewrt-timing-equaliser"), secrets.DefaultParams())
	if err != nil {
		// Only reachable if the parameters themselves are invalid, which would
		// mean no password could ever be hashed. Fail loudly rather than run
		// with a login path that leaks which accounts exist.
		panic("api: cannot derive the timing-equaliser hash: " + err.Error())
	}
	srv.dummyHash = h
	return srv
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Sweep expires idle sessions and lapsed login lockouts. The daemon calls it on
// the maintenance tick rather than running a timer per table.
func (s *Server) Sweep() {
	now := s.now()
	s.sessions.sweep(now)
	s.throttle.sweep(now)
	if s.tokenFailures != nil {
		s.tokenFailures.sweep(now)
	}
	if s.tokenRate != nil {
		s.tokenRate.sweep(now)
	}
	if s.mcpRate != nil {
		s.mcpRate.sweep(now)
	}
	if s.tokenKnown != nil {
		s.tokenKnown.sweep(now)
	}
	if s.diagnostics != nil {
		s.diagnostics.sweep(now)
	}
	if s.backups != nil {
		s.backups.sweep(now)
	}
	if s.restores != nil {
		s.restores.sweep(now)
	}
}

type protectedRoute struct {
	pattern string
	role    store.AccountRole
	handler http.HandlerFunc
}

// protectedRoutes is the complete authorization policy for the authenticated
// API. Dynamic event authorization is tightened further after the event scope
// or category is known.
func (s *Server) protectedRoutes() []protectedRoute {
	return []protectedRoute{
		{"POST /api/v1/logout", store.RoleViewer, s.handleLogout},
		{"GET /api/v1/session", store.RoleViewer, s.handleSession},
		{"POST /api/v1/session/password", store.RoleViewer, s.handleChangePassword},
		{"POST /api/v1/session/reauth", store.RoleViewer, s.handleReauth},
		{"GET /api/v1/account", store.RoleViewer, s.handleAccount},
		{"GET /api/v1/account/sessions", store.RoleViewer, s.handleAccountSessions},
		{"DELETE /api/v1/account/sessions/{session_id}", store.RoleViewer, s.handleRevokeOwnSession},
		{"GET /api/v1/accounts", store.RoleOwner, s.handleAccounts},
		{"GET /api/v1/accounts/{id}/sessions", store.RoleOwner, s.handleAdminSessions},
		{"GET /api/v1/tokens", store.RoleOwner, s.handleAPITokens},
		{"GET /api/v1/mcp", store.RoleOwner, s.handleMCPAccess},

		{"GET /api/v1/devices", store.RoleViewer, s.handleDevices},
		{"GET /api/v1/devices/trends", store.RoleViewer, s.handleDeviceTrends},
		{"GET /api/v1/devices/{id}", store.RoleViewer, s.handleDevice},
		{"GET /api/v1/devices/{id}/series", store.RoleViewer, s.handleDeviceSeries},
		{"GET /api/v1/devices/{id}/overhead", store.RoleViewer, s.handleOverhead},
		{"GET /api/v1/devices/{id}/ports", store.RoleViewer, s.handleSwitchPorts},
		{"PUT /api/v1/devices/{id}/ports/order", store.RoleAdmin, s.handleSetPortOrder},
		{"PUT /api/v1/devices/{id}/ports/{key}/setting", store.RoleOwner, s.handleSetPortSetting},
		{"POST /api/v1/devices/{id}/focus", store.RoleViewer, s.handleFocus},
		{"POST /api/v1/devices/{id}/poll-interval", store.RoleAdmin, s.handlePollInterval},
		{"POST /api/v1/devices/{id}/paused", store.RoleAdmin, s.handlePause},
		{"POST /api/v1/devices/{id}/name", store.RoleAdmin, s.handleRename},
		{"POST /api/v1/devices/adopt", store.RoleAdmin, s.handleAdopt},
		{"POST /api/v1/devices/inspect", store.RoleAdmin, s.handleInspect},
		{"POST /api/v1/devices/{id}/unadopt", store.RoleAdmin, s.handleUnadopt},
		{"POST /api/v1/devices/{id}/refresh-acl", store.RoleAdmin, s.handleRefreshACL},
		{"GET /api/v1/devices/{id}/capabilities/lldp", store.RoleAdmin, s.handleLLDPStatus},
		{"POST /api/v1/devices/{id}/capabilities/lldp", store.RoleAdmin, s.handleLLDPCapability},
		{"POST /api/v1/devices/{id}/reprobe", store.RoleAdmin, s.handleReprobe},
		{"POST /api/v1/devices/{id}/foreign/{section}/note", store.RoleAdmin, s.handleForeignNote},
		{"POST /api/v1/roaming/neighbours", store.RoleAdmin, s.handleNeighbours},
		{"GET /api/v1/roaming/neighbours", store.RoleViewer, s.handleLastNeighbours},
		{"GET /api/v1/site/mesh-health", store.RoleViewer, s.handleMeshHealth},
		{"GET /api/v1/site/roaming-status", store.RoleViewer, s.handleRoamingStatus},
		{"GET /api/v1/site/steering-status", store.RoleViewer, s.handleSteeringStatus},
		{"POST /api/v1/site/verify-on-air", store.RoleOperator, s.handleOnAir},

		{"GET /api/v1/site", store.RoleViewer, s.handleSite},
		{"POST /api/v1/site/name", store.RoleAdmin, s.handleSiteName},
		{"GET /api/v1/site/wlans/{id}", store.RoleViewer, s.handleGetWLAN},
		{"POST /api/v1/site/wlans", store.RoleAdmin, s.handleSaveWLAN},
		{"POST /api/v1/site/wlans/{id}", store.RoleAdmin, s.handleSaveWLAN},
		{"DELETE /api/v1/site/wlans/{id}", store.RoleAdmin, s.handleDeleteWLAN},
		{"GET /api/v1/site/meshes/{id}", store.RoleViewer, s.handleGetMesh},
		{"POST /api/v1/site/meshes", store.RoleAdmin, s.handleSaveMesh},
		{"POST /api/v1/site/meshes/{id}", store.RoleAdmin, s.handleSaveMesh},
		{"DELETE /api/v1/site/meshes/{id}", store.RoleAdmin, s.handleDeleteMesh},
		{"POST /api/v1/site/uplinks", store.RoleAdmin, s.handleSaveUplink},
		{"POST /api/v1/site/uplinks/{id}", store.RoleAdmin, s.handleSaveUplink},
		{"DELETE /api/v1/site/uplinks/{id}", store.RoleAdmin, s.handleDeleteUplink},
		{"POST /api/v1/site/groups", store.RoleAdmin, s.handleSaveGroup},
		{"POST /api/v1/site/groups/{id}", store.RoleAdmin, s.handleSaveGroup},
		{"DELETE /api/v1/site/groups/{id}", store.RoleAdmin, s.handleDeleteGroup},
		{"POST /api/v1/site/networks", store.RoleAdmin, s.handleSaveNetwork},
		{"POST /api/v1/site/networks/{id}", store.RoleAdmin, s.handleSaveNetwork},
		{"DELETE /api/v1/site/networks/{id}", store.RoleAdmin, s.handleDeleteNetwork},
		{"POST /api/v1/site/zones/{name}", store.RoleAdmin, s.handleSaveZonePolicy},
		{"DELETE /api/v1/site/zones/{name}", store.RoleAdmin, s.handleDeleteZonePolicy},
		{"GET /api/v1/site/policies", store.RoleViewer, s.handlePolicies},
		{"POST /api/v1/site/policies", store.RoleAdmin, s.handleSavePolicy},
		{"POST /api/v1/site/policies/{id}", store.RoleAdmin, s.handleSavePolicy},
		{"DELETE /api/v1/site/policies/{id}", store.RoleAdmin, s.handleDeletePolicy},
		{"POST /api/v1/site/policy-sets", store.RoleAdmin, s.handleSavePolicySet},
		{"POST /api/v1/site/policy-sets/{id}", store.RoleAdmin, s.handleSavePolicySet},
		{"DELETE /api/v1/site/policy-sets/{id}", store.RoleAdmin, s.handleDeletePolicySet},
		{"POST /api/v1/site/object-manager/compile", store.RoleAdmin, s.handleCompileObjects},
		{"POST /api/v1/clients/{mac}/policy", store.RoleAdmin, s.handleSaveClientPolicy},
		{"POST /api/v1/site/devices/{id}/override", store.RoleAdmin, s.handleSetOverride},
		{"GET /api/v1/site/preview", store.RoleAdmin, s.handlePreview},
		{"POST /api/v1/site/apply", store.RoleAdmin, s.handleApply},
		{"GET /api/v1/site/apply/{operation_id}", store.RoleAdmin, s.handleApplyOperationStatus},

		{"GET /api/v1/discovery", store.RoleAdmin, s.handleScanPlan},
		{"POST /api/v1/discovery/scan", store.RoleAdmin, s.handleScan},
		{"GET /api/v1/stats/{kind}", store.RoleViewer, s.handleStats},
		{"GET /api/v1/reports/routers", store.RoleViewer, s.handleRouterReport},
		{"GET /api/v1/reports/clients", store.RoleViewer, s.handleClientReport},
		{"GET /api/v1/reports/roams", store.RoleViewer, s.handleRoamReport},
		{"GET /api/v1/clients", store.RoleViewer, s.handleClients},
		{"GET /api/v1/clients/{mac}/observability", store.RoleViewer, s.handleClientObservability},
		{"GET /api/v1/clients/signal", store.RoleViewer, s.handleSignalMatrix},
		{"GET /api/v1/events", store.RoleViewer, s.handleEvents},
		{"GET /api/v1/events/{id}", store.RoleViewer, s.handleEventDetail},
		{"GET /api/v1/topology", store.RoleViewer, s.handleTopology},
		{"GET /api/v1/topology/history", store.RoleViewer, s.handleTopologyHistory},
		{"GET /api/v1/topology/layout", store.RoleViewer, s.handleTopologyLayout},
		{"PUT /api/v1/topology/layout", store.RoleOperator, s.handleSaveTopologyLayout},
		{"POST /api/v1/topology/pins", store.RoleOperator, s.handleSetTopologyPin},
		{"DELETE /api/v1/topology/pins/{id}", store.RoleOperator, s.handleRemoveTopologyPin},
		{"GET /api/v1/topology/rack", store.RoleViewer, s.handleRack},
		{"PUT /api/v1/topology/rack", store.RoleOperator, s.handleSaveRack},
		{"DELETE /api/v1/topology/rack", store.RoleOperator, s.handleRemoveRack},
		{"GET /api/v1/radios", store.RoleViewer, s.handleRadios},
		{"GET /api/v1/wifi-quality", store.RoleViewer, s.handleWiFiQuality},
		{"POST /api/v1/devices/{id}/radios/{radio}/scan", store.RoleOperator, s.handleRadioScan},
		{"GET /api/v1/dashboard", store.RoleViewer, s.handleDashboard},
		{"GET /api/v1/alerts", store.RoleViewer, s.handleAlerts},
		{"POST /api/v1/alerts/rules", store.RoleOwner, s.handleSaveAlertRule},
		{"PUT /api/v1/alerts/rules/{id}", store.RoleOwner, s.handleSaveAlertRule},
		{"PUT /api/v1/alerts/rules/{id}/enabled", store.RoleOwner, s.handleSetAlertRuleEnabled},
		{"DELETE /api/v1/alerts/rules/{id}", store.RoleOwner, s.handleDeleteAlertRule},
		{"POST /api/v1/alerts/delivery", store.RoleOwner, s.handleAlertDelivery},
		{"POST /api/v1/alerts/channels", store.RoleOwner, s.handleSaveAlertChannel},
		{"PUT /api/v1/alerts/channels/{id}", store.RoleOwner, s.handleSaveAlertChannel},
		{"DELETE /api/v1/alerts/channels/{id}", store.RoleOwner, s.handleDeleteAlertChannel},
		{"POST /api/v1/alerts/channels/{id}/test", store.RoleOwner, s.handleTestAlertChannel},
		{"POST /api/v1/alerts/push/key", store.RoleOwner, s.handleAlertPushKey},
		{"POST /api/v1/alerts/push/subscriptions", store.RoleOwner, s.handleSubscribeAlertPush},
		{"GET /api/v1/firmware", store.RoleViewer, s.handleFirmware},
		{"GET /api/v1/updates", store.RoleViewer, s.handleUpdates},
		{"POST /api/v1/updates/check", store.RoleAdmin, s.handleCheckUpdates},
		{"POST /api/v1/devices/{id}/firmware/check", store.RoleAdmin, s.handleFirmwareCheck},
		{"GET /api/v1/integrations/adguard", store.RoleViewer, s.handleAdGuardConfig},
		{"GET /api/v1/integrations/adguard/history", store.RoleViewer, s.handleAdGuardHistory},
		{"GET /api/v1/integrations/snmp", store.RoleViewer, s.handleSNMP},
		{"GET /api/v1/integrations/mqtt", store.RoleOwner, s.handleMQTT},
		{"POST /api/v1/integrations/mqtt/test", store.RoleOwner, s.handleMQTTTest},
		{"POST /api/v1/integrations/adguard/check", store.RoleAdmin, s.handleAdGuardCheck},
		{"POST /api/v1/devices/{id}/wireguard/check", store.RoleAdmin, s.handleWireGuardCheck},
		{"GET /api/v1/devices/{id}/wireguard", store.RoleViewer, s.handleWireGuardPeers},
		{"PUT /api/v1/devices/{id}/wireguard/peer-setting", store.RoleOwner, s.handleSetWireGuardPeerSetting},
		{"GET /api/v1/speedtests", store.RoleViewer, s.handleSpeedTests},
		{"POST /api/v1/speedtests", store.RoleOperator, s.handleStartSpeedTest},
		{"GET /api/v1/speedtests/{id}", store.RoleViewer, s.handleSpeedTest},
		{"POST /api/v1/speedtests/{id}/cancel", store.RoleOperator, s.handleCancelSpeedTest},
		{"POST /api/v1/site/internet-plan", store.RoleAdmin, s.handleSetInternetPlan},
		{"GET /api/v1/diagnostics", store.RoleAdmin, s.handleDiagnostics},
		{"POST /api/v1/diagnostics", store.RoleAdmin, s.handleStartDiagnostics},
		{"GET /api/v1/diagnostics/{id}", store.RoleAdmin, s.handleDiagnosticJob},
		{"POST /api/v1/diagnostics/{id}/cancel", store.RoleAdmin, s.handleCancelDiagnostics},
		{"GET /api/v1/diagnostics/{id}/download", store.RoleAdmin, s.handleDownloadDiagnostics},
		{"GET /api/v1/backups", store.RoleOwner, s.handleBackups},
		{"GET /api/v1/backups/{id}", store.RoleOwner, s.handleBackupJob},
		{"GET /api/v1/restores", store.RoleOwner, s.handleRestores},
		{"GET /api/v1/restores/previews/{id}", store.RoleOwner, s.handleRestorePreview},
		{"GET /api/v1/restores/suppression", store.RoleOwner, s.handleRestoreSuppression},
		{"GET /api/v1/live", store.RoleViewer, s.handleLive},
	}
}

// sessionOnlyRoutes act on the browser session itself, so an API token is
// refused on them whatever its role.
var sessionOnlyRoutes = map[string]bool{
	"POST /api/v1/logout":                          true,
	"GET /api/v1/session":                          true,
	"POST /api/v1/session/password":                true,
	"POST /api/v1/session/reauth":                  true,
	"GET /api/v1/account":                          true,
	"GET /api/v1/account/sessions":                 true,
	"DELETE /api/v1/account/sessions/{session_id}": true,
	"GET /api/v1/live":                             true,
}

// reauthenticatedRoutes is the complete step-up policy. Keeping it separate
// makes omission testable: every owner account mutation is registered here or
// it is not registered at all.
func (s *Server) reauthenticatedRoutes() []protectedRoute {
	return []protectedRoute{
		{"POST /api/v1/integrations/adguard", store.RoleOwner, s.handleSaveAdGuard},
		{"DELETE /api/v1/integrations/adguard", store.RoleOwner, s.handleDeleteAdGuard},
		{"PUT /api/v1/integrations/adguard/history", store.RoleOwner, s.handleSetAdGuardHistory},
		{"POST /api/v1/integrations/snmp", store.RoleOwner, s.handleAddSNMP},
		{"PUT /api/v1/integrations/snmp/{id}", store.RoleOwner, s.handleSaveSNMP},
		{"DELETE /api/v1/integrations/snmp/{id}", store.RoleOwner, s.handleDeleteSNMP},
		{"PUT /api/v1/speedtests/provider", store.RoleOwner, s.handleSetSpeedTestProvider},
		{"PUT /api/v1/clients/sticky-threshold", store.RoleOwner, s.handleSetStickyThreshold},
		{"PUT /api/v1/alerts/private-ntfy", store.RoleOwner, s.handleSetPrivateNtfy},
		{"POST /api/v1/accounts", store.RoleOwner, s.handleCreateAccount},
		{"PATCH /api/v1/accounts/{id}/role", store.RoleOwner, s.handleSetAccountRole},
		{"PATCH /api/v1/accounts/{id}/enabled", store.RoleOwner, s.handleSetAccountEnabled},
		{"DELETE /api/v1/accounts/{id}", store.RoleOwner, s.handleDeleteAccount},
		{"POST /api/v1/accounts/{id}/password", store.RoleOwner, s.handleResetAccountPassword},
		{"DELETE /api/v1/accounts/{id}/sessions/{session_id}", store.RoleOwner, s.handleRevokeAdminSession},
		{"DELETE /api/v1/accounts/{id}/sessions", store.RoleOwner, s.handleRevokeAdminSessions},
		{"POST /api/v1/backups", store.RoleOwner, s.handleStartBackup},
		{"POST /api/v1/backups/{id}/cancel", store.RoleOwner, s.handleCancelBackup},
		{"GET /api/v1/backups/{id}/download", store.RoleOwner, s.handleDownloadBackup},
		{"POST /api/v1/restores/uploads", store.RoleOwner, s.handleRestoreUpload},
		{"POST /api/v1/restores/previews", store.RoleOwner, s.handleStartRestorePreview},
		{"POST /api/v1/restores/previews/{id}/cancel", store.RoleOwner, s.handleCancelRestorePreview},
		{"POST /api/v1/restores/previews/{id}/confirm", store.RoleOwner, s.handleConfirmRestore},
		{"POST /api/v1/restores/suppression/resume", store.RoleOwner, s.handleResumeRouterWrites},
		{"POST /api/v1/tokens", store.RoleOwner, s.handleCreateAPIToken},
		{"DELETE /api/v1/tokens/{id}", store.RoleOwner, s.handleRevokeAPIToken},
		{"PUT /api/v1/mcp", store.RoleOwner, s.handleSetMCPAccess},
		{"POST /api/v1/integrations/mqtt", store.RoleOwner, s.handleSaveMQTT},
		{"DELETE /api/v1/integrations/mqtt", store.RoleOwner, s.handleDeleteMQTT},
		{"PUT /api/v1/integrations/mqtt/enabled", store.RoleOwner, s.handleSetMQTTEnabled},
		{"PUT /api/v1/integrations/mqtt/discovery", store.RoleOwner, s.handleSetMQTTDiscovery},
		{"POST /api/v1/updates/install", store.RoleOwner, s.handleStartControllerUpdate},
		{"POST /api/v1/updates/install/cancel", store.RoleOwner, s.handleCancelControllerUpdate},
	}
}

// Routes returns the API handler, to be mounted under /api/v1/.
//
// Only three routes are unauthenticated, and each is a deliberate exception:
// the setup-state probe (one bit, no data), first-run enrolment (which stops
// working the moment an account exists), and login itself.
func (s *Server) Routes() http.Handler {
	if s.operations != nil {
		s.operations.setSuppression(s.RouterWriteSuppression.Active)
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/setup", s.handleSetupState)
	// These two are unauthenticated, so the CSRF token cannot protect them —
	// there is no session to carry one yet. A same-origin gate stands in.
	// /setup especially: on a fresh controller it creates the administrator
	// account, and a cross-site POST could claim the install.
	mux.HandleFunc("POST /api/v1/setup", requireSameOrigin(s.handleSetup))
	mux.HandleFunc("POST /api/v1/login", requireSameOrigin(s.handleLogin))

	private := http.NewServeMux()
	for _, route := range s.protectedRoutes() {
		handler := s.auditTokenWrites(route.pattern, route.handler)
		if sessionOnlyRoutes[route.pattern] {
			handler = requireSession(handler)
		}
		private.Handle(route.pattern, s.requireRole(route.role, handler))
	}
	for _, route := range s.reauthenticatedRoutes() {
		private.Handle(route.pattern, s.requireRole(route.role,
			s.requireRecentReauth(route.handler)))
	}

	mux.Handle("/api/v1/", s.requireAuth(private))
	mux.Handle("/mcp", s.mcpHandler())
	return noStore(s.instanceID, s.admitRequests(mux))
}

// noStore keeps API responses out of caches. Everything here is either live
// fleet state or scoped to one signed-in operator, and neither should survive
// in a shared cache or a browser's back-forward store.
func noStore(instanceID string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-OonfeeWRT-Instance", instanceID)
		next.ServeHTTP(w, r)
	})
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// The status line is already sent, so this cannot become an error
		// response. Logging is all that is left, and silence would be worse.
		slog.Default().Debug("api: could not write response body", "err", err)
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func writeCodedErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": msg, "code": code})
}

// maxBody bounds a request body. Every endpoint here takes a small JSON object,
// and an unbounded reader on an unauthenticated route is a memory exhaustion
// primitive.
const maxBody = 64 << 10

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONLimit(w, r, v, maxBody)
}

// decodeJSONLimit is decodeJSON for the few routes whose bounded body is
// larger than maxBody (the shared topology layout).
func decodeJSONLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	// Requiring a JSON content type is complementary CSRF hardening, not
	// pedantry: an HTML form can only send urlencoded, multipart or text/plain,
	// so a cross-site form post cannot reach any handler that insists on JSON.
	if ct := r.Header.Get("Content-Type"); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
			writeCodedErr(w, http.StatusUnsupportedMediaType, "invalid_request",
				"request body must be application/json")
			return false
		}
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeCodedErr(w, http.StatusBadRequest, "invalid_request", "malformed request body")
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeCodedErr(w, http.StatusBadRequest, "invalid_request", "malformed request body")
		return false
	}
	return true
}

// pathID reads a numeric path segment.
func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid "+name)
		return 0, false
	}
	return id, true
}

// notFound distinguishes a missing row from a broken query, so a client can
// tell "this device was removed" from "the controller is unwell".
func handleStoreErr(w http.ResponseWriter, err error, what string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, what+" not found")
		return true
	}
	writeErr(w, http.StatusInternalServerError, "could not read "+what)
	return true
}

func itoa(n int) string { return strconv.Itoa(n) }

// queryInt reads an optional integer query parameter.
func queryInt(r *http.Request, name string, def, minV, maxV int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil {
		return def
	}
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// queryTime reads a unix-seconds query parameter.
func queryTime(r *http.Request, name string, def time.Time) time.Time {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def
	}
	sec, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return def
	}
	return time.Unix(sec, 0)
}
