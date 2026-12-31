// Package daemon is where the Phase 0 packages meet: it opens the store and the
// controller secret keyring, serves HTTP, and shuts down without abandoning a device
// mid-apply.
//
// There is very little logic here on purpose. Everything this package does that
// is interesting is an ordering constraint — what must be open before what, and
// what must finish before the process exits — and ordering constraints are
// easier to get right when they are all in one file.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // the pure-Go driver, per decision D3

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/applyengine"
	"github.com/aiden0rchad/oonfeewrt/internal/collector"
	"github.com/aiden0rchad/oonfeewrt/internal/processlock"
	"github.com/aiden0rchad/oonfeewrt/internal/restoreswap"
	"github.com/aiden0rchad/oonfeewrt/internal/secrets"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/telemetry"
)

// driverName is the SQLite driver registered by the blank import above. store
// takes it as an argument so it does not force a driver on its dependents.
const driverName = "sqlite"

// clientPresenceCache is one device's presence proofs. sources holds each
// source's current set, seenBy each source's newest proof per MAC (retained
// like the inventory, so a departed client keeps its last-seen time and the
// source that gave it), answered when each source last answered, failed
// when a read of each source last failed (never before its last answer, so a
// clock stepped back cannot make a failure look older than that answer), and
// recovered when each source first answered after its latest failure.
type clientPresenceCache struct {
	sources   map[string]collector.ClientPresence
	seenBy    map[string]collector.ClientPresence
	answered  map[string]int64
	failed    map[string]int64
	recovered map[string]int64
}

// Daemon is a running controller.
type Daemon struct {
	Config                 Config
	Log                    *slog.Logger
	controllerLog          *rotatingLog
	controllerLogOnce      sync.Once
	controllerLogErr       error
	processLock            *processlock.Lock
	Store                  *store.DB
	Keys                   *secrets.Keeper
	restoreOwnerInstanceID string
	restoreApplied         restoreswap.Result
	restoreRestart         chan RestartRequest
	restoreRestartOnce     sync.Once
	restoreRestartAccepted atomic.Bool
	updateHandoff          chan struct{}
	updateHandoffOnce      sync.Once
	updateTrial            atomic.Bool
	suppressionMu          sync.RWMutex
	suppression            restoreswap.Suppression
	lifetimeCtx            context.Context
	shutdownOps            shutdownOperations

	// resolver is consulted once at the start of inspect/adoption. Keeping the
	// dependency here makes the workflow's address pin testable without changing
	// global DNS state.
	resolver hostResolver

	// adoptMu serialises the pre-touch inventory checks with the adoption
	// transaction. Without it two simultaneous gateway requests can both see
	// an empty slot, bootstrap two routers, and only discover the conflict after
	// credentials and ACLs have been installed.
	adoptMu sync.Mutex

	// nbrMu guards lastNeighbourRun: the most recent 802.11k cycle, kept so the
	// screen can report what happened without making it happen.
	nbrMu            sync.Mutex
	lastNeighbourRun *neighbourRun

	// applies tracks in-flight applies so shutdown can wait for them.
	applies applyBarrier
	// deviceOps prevents an apply and un-adopt from mutating the same router and
	// ownership ledger at once. It is keyed per device, so unrelated routers do
	// not block each other.
	deviceOps deviceOperationGate

	// reprobes serialises capability probes per device and rate-limits the
	// automatic ones. A probe is a burst of calls against a budget that allows
	// one per minute, so two at once is worse than twice as expensive: they
	// interleave on one rpcd.
	reprobes reprobeGate

	// Samples is the in-RAM telemetry ring. It exists from Open so that a
	// device polled before the maintainer starts is still recorded.
	Samples *telemetry.Store
	// telemetryLifecycle keeps a flush's drain+database write atomic with
	// device deletion+sample purge. Device IDs are reusable, so neither
	// operation may cross the other's boundary.
	telemetryLifecycle sync.Mutex

	// trackMu serialises Track, so that its read of a device's pause and the
	// poller registration that follows are one step. See Track.
	trackMu sync.Mutex

	// livePause orders a pause's commit against the live WireGuard helper
	// check (ReadWireGuard): the check holds its device's read lock from its
	// last pause check through its router call, and a pause takes the write
	// lock around its commit. So a check either finishes before the pause
	// commits or sees it, and never starts a router call after it.
	livePause livePauseGate

	// api is built in routes(), which Open calls; it is kept so the maintenance
	// tick can sweep expired sessions.
	api *api.Server

	mu        sync.Mutex
	collector *collector.Collector
	// lastVitals is the uptime, load, memory and client count of each device's
	// newest SUCCESSFUL poll, with that poll's time. A failed poll does not
	// replace the entry; it withdraws the client total and per-radio split
	// (withdrawRadioEvidence), which are claims about now. No entry means no
	// successful poll since this process started.
	lastVitals map[int64]api.DeviceVitals
	// lastStations is which clients the last poll saw associated, per device,
	// keyed by lower-case MAC, and whether that poll's AP reads were complete.
	lastStations map[int64]liveStationRecord
	// lastPresence keeps authoritative client reachability timestamps. Host
	// hints and DHCP leases are deliberately absent: they are inventory and can
	// remain after a client leaves.
	lastPresence map[int64]*clientPresenceCache
	// lastNetworks is the IPv4 networks each device last reported having, which
	// place an adopted gateway relative to an access point.
	lastNetworks map[int64][]collector.Network

	// sinkMu guards the poll sink's identity-keyed carry-forward state. These
	// values are deliberately process-local, but device IDs are reusable, so
	// deletion must invalidate them at the same boundary as the inventory row.
	sinkMu         sync.Mutex
	sinkUp         map[int64]bool
	sinkKnown      map[int64]bool
	sinkFirmware   map[int64]string
	logIngest      *logIngestor
	topologyIngest *topologyIngestor
	cascadeIngest  *cascadeGrouper

	// meshes retains the poll-derived half of every backhaul reading. In RAM
	// because it describes right now: a stale interface list read back from
	// disk would answer "is this up" with something that was once true.
	meshes meshStore
	// roaming retains the read-back and hostapd counters behind the 802.11r/k/v
	// status, in RAM for the same reason.
	roaming roamingStore
	// steering retains each device's last usteer reading, in RAM for the
	// same reason.
	steering steeringStore
	// ports retains each switch's last port reads (Phase 28a), in RAM for the
	// same reason.
	ports portsStore
	// wireGuard retains each device's last WireGuard read (Phase 33), in RAM.
	wireGuard wireGuardStore

	maint         *telemetry.Maintainer
	maintDone     chan struct{}
	maintStop     context.CancelFunc
	neighbourStop context.CancelFunc
	neighbourDone chan struct{}

	http      *http.Server
	ln        net.Listener
	startedAt time.Time
}

// Open brings up everything the daemon owns, in dependency order, and returns a
// Daemon that is ready to Serve.
//
// The listener is bound here rather than in Serve so that "the port is already
// in use" is reported before the keyring is opened — failing after prompting an
// operator for a passphrase is a small rudeness that is entirely avoidable.
func Open(ctx context.Context, cfg Config, log *slog.Logger) (*Daemon, error) {
	process := NewProcess(cfg, log)
	defer process.Close()
	return process.Open(ctx)
}

type passphraseSource func(bool) ([]byte, error)

func open(ctx context.Context, cfg Config, log *slog.Logger,
	acquirePassphrase passphraseSource) (*Daemon, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	// A drain shorter than an apply can possibly take is a config that turns
	// every full-window apply into the engine's one alarming outcome. Warned
	// rather than refused: a deliberately tiny drain is how the shutdown path
	// itself gets tested, and refusing it would break testing the thing this
	// warning is about.
	if min := applyengine.MinApplyBudget(); cfg.ApplyDrain < min {
		log.Warn("apply drain is shorter than an apply can take; applies that "+
			"need the full rollback window will report \"unknown\" with the "+
			"change still on the device",
			"apply_drain", cfg.ApplyDrain, "minimum", min)
	}
	// 0700: the directory holds the database and the keyring, and nothing else
	// on the host has any business reading either.
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("daemon: create data directory: %w", err)
	}
	// MkdirAll leaves an existing directory's mode unchanged. A data directory
	// commonly starts life as a normal 0755 folder created by an operator or
	// service manager; accepting that mode exposes database backups and the
	// keyring filename even though newly created directories are private.
	if err := os.Chmod(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("daemon: secure data directory: %w", err)
	}
	instanceLock, err := processlock.Acquire(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("daemon: exclusive controller access: %w", err)
	}
	keepInstanceLock := false
	defer func() {
		if !keepInstanceLock {
			_ = instanceLock.Close()
		}
	}()

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, fmt.Errorf("daemon: listen on %s: %w", cfg.Listen, err)
	}
	controllerLog, err := openControllerLog(cfg.DataDir)
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("daemon: %w", err)
	}
	log = withControllerLog(log, controllerLog)
	keepControllerLog := false
	defer func() {
		if !keepControllerLog {
			_ = controllerLog.Close()
		}
	}()

	instanceID, err := newRestoreOwnerInstanceID()
	if err != nil {
		ln.Close()
		return nil, err
	}
	d := &Daemon{Config: cfg, Log: log, controllerLog: controllerLog, processLock: instanceLock, ln: ln, resolver: net.DefaultResolver,
		startedAt: time.Now(),
		Samples:   telemetry.New(telemetry.Options{}), lifetimeCtx: ctx,
		restoreOwnerInstanceID: instanceID, restoreRestart: make(chan RestartRequest, 1),
		updateHandoff: make(chan struct{}, 1)}
	pendingRestore, err := restoreswap.HasPending(cfg.DataDir)
	d.updateTrial.Store(cfg.UpdateTrialID != "")
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("daemon: inspect pending controller restore: %w", err)
	}
	firstRun, err := keyringFirstRun(cfg, pendingRestore)
	if err != nil {
		ln.Close()
		return nil, err
	}
	passphrase, err := acquirePassphrase(firstRun)
	if err != nil {
		ln.Close()
		return nil, err
	}
	defer clear(passphrase)
	if err := d.reconcileRestoreStartup(ctx, passphrase); err != nil {
		ln.Close()
		return nil, err
	}
	firstRun, err = keyringFirstRun(cfg, false)
	if err != nil {
		ln.Close()
		return nil, err
	}
	if err := d.openKeyring(cfg, firstRun, passphrase); err != nil {
		ln.Close()
		return nil, err
	}
	// Migration is one-way, so copy an older database and its keyring aside
	// first. A copy that cannot be made stops the start before anything changes.
	preUpgrade, err := store.PreUpgradeCopy(ctx, driverName, cfg.DBPath(), secrets.DefaultPath(cfg.DataDir))
	if err != nil {
		d.Keys.Close()
		ln.Close()
		return nil, err
	}
	if preUpgrade != nil {
		log.Info("copied the database and keyring aside before upgrading; to go back, restore them from this folder",
			"path", preUpgrade.Dir, "from_schema", preUpgrade.From, "to_schema", preUpgrade.To)
	}
	db, err := store.Open(ctx, driverName, cfg.DBPath(), d.Keys)
	if err != nil {
		d.Keys.Close()
		ln.Close()
		return nil, err
	}
	if preUpgrade != nil {
		_ = db.LogEvent(ctx, store.Event{
			Category: "audit", Severity: "info", Event: "controller.pre_upgrade_copy",
			Detail: map[string]any{
				"path": preUpgrade.Dir, "from_schema": preUpgrade.From, "to_schema": preUpgrade.To,
			},
		})
	}
	// Recovery is daemon lifecycle policy, not a side effect of opening the
	// database. Read-only diagnostic tools also open this store; letting one of
	// them mark a live Apply interrupted would turn observation into mutation.
	if err := db.RecoverApplyOperations(ctx, time.Now().Unix()); err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, fmt.Errorf("daemon: recover apply operations: %w", err)
	}
	if _, err := db.RecoverRadioScans(ctx, time.Now().UnixMilli()); err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, fmt.Errorf("daemon: recover radio scans: %w", err)
	}
	recoveredTests, err := db.RecoverSpeedTests(ctx, time.Now().UnixMilli())
	if err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, fmt.Errorf("daemon: recover speed tests: %w", err)
	}
	if len(recoveredTests) > 0 {
		log.Warn("reconciled interrupted controller speed tests", "count", len(recoveredTests))
	}
	// SQLite creates its database, WAL, and shared-memory files using the process
	// umask. The 0700 directory is the hard boundary while they are created; make
	// each file private too so copied backups and diagnostics retain safe modes.
	for i, path := range []string{cfg.DBPath(), cfg.DBPath() + "-wal", cfg.DBPath() + "-shm"} {
		err := os.Chmod(path, 0o600)
		if err == nil || i > 0 && errors.Is(err, os.ErrNotExist) {
			continue
		}
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, fmt.Errorf("daemon: secure database file %s: %w", path, err)
	}
	prunedEvents, err := db.PruneEvents(ctx, time.Now(), store.DefaultRetention())
	if err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, fmt.Errorf("daemon: prune retained events at startup: %w", err)
	}
	if prunedEvents > 0 {
		log.Info("pruned retained events at startup", "events", prunedEvents)
	}
	compactedEvents, err := db.CompactOpenWRTIPv6RANoDefaultRouteEvents(ctx)
	if err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, fmt.Errorf("daemon: compact repeated IPv6 RA events at startup: %w", err)
	}
	if compactedEvents > 0 {
		log.Info("condensed repeated IPv6 RA warnings at startup", "events", compactedEvents)
	}
	d.Store = db
	// Every start draws its poll identities above every earlier start's, so a
	// rollup window written before a restart or a clock step is merged with,
	// not mistaken for, this run's (store.WriteRollups).
	generation, err := db.NextPollGeneration(ctx)
	if err == nil {
		err = d.Samples.SetPollGeneration(generation)
	}
	if err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, fmt.Errorf("daemon: start poll generation: %w", err)
	}
	if err := d.recordAppliedRestore(ctx); err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, err
	}
	if err := d.recordUpdateOutcome(ctx, cfg.UpdateTrialID); err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, fmt.Errorf("daemon: record controller update outcome: %w", err)
	}

	handler, err := d.routes()
	if err != nil {
		db.Close()
		d.Keys.Close()
		ln.Close()
		return nil, err
	}
	d.http = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	keepControllerLog = true
	keepInstanceLock = true
	return d, nil
}

// openKeyring acquires the passphrase and opens (or creates) the keyring.
//
// Whether this is a first run is decided by the file's absence and reported to
// the operator, because "created a new keyring" and "opened the existing one"
// look identical from the outside and mean opposite things: the first, on a
// system that already had devices, means the data directory is not the one they
// think it is.
func (d *Daemon) openKeyring(cfg Config, firstRun bool, passphrase []byte) error {
	path := secrets.DefaultPath(cfg.DataDir)
	keeper, created, err := secrets.OpenOrCreate(path, passphrase, secrets.DefaultParams())
	if err != nil {
		return unlockHint(cfg, path, err)
	}
	d.Keys = keeper
	if created {
		d.Log.Warn("created a new controller secret keyring; if this system already had "+
			"a controller database, the data directory is not the one you think it is",
			"path", path)
	} else {
		d.Log.Info("controller secret keyring opened", "path", path)
	}
	return nil
}

// Addr reports the bound address, which matters when Listen was ":0".
func (d *Daemon) Addr() string {
	if d.ln == nil {
		return ""
	}
	return d.ln.Addr().String()
}

// Serve runs until ctx is cancelled, then shuts down and returns.
//
// A nil return means a clean shutdown. An error means either the server failed
// or shutdown did not complete within its budget — and in the latter case the
// error names what was still running, because "shutdown timed out" on its own
// tells an operator nothing about whether a device was left mid-apply.
func (d *Daemon) Serve(ctx context.Context) error {
	errc := make(chan error, 1)
	go func() {
		d.Log.Info("listening", "addr", d.Addr())
		err := d.http.Serve(d.ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errc <- err
	}()

	select {
	case err := <-errc:
		// The server stopped on its own; still run shutdown so the database is
		// checkpointed and the key material is zeroed.
		return errors.Join(err, d.shutdown())
	case <-ctx.Done():
		d.Log.Info("shutting down")
		err := d.shutdown()
		<-errc // Serve has returned by now; drain so the goroutine does not leak.
		return err
	case request := <-d.restoreRestart:
		d.Log.Info("controlled controller-restore restart requested")
		err := d.shutdownForRestore()
		<-errc
		if err != nil {
			return err
		}
		return &RestoreRestartError{Request: request}
	case <-d.updateHandoff:
		d.Log.Info("controller update handoff requested; shutting down")
		err := d.shutdown()
		<-errc
		if err != nil {
			return err
		}
		return ErrUpdateHandoff
	}
}

// shutdown implements the §11 contract, in the order the contract requires.
func (d *Daemon) shutdown() error {
	return d.shutdownLifecycle(false)
}

func (d *Daemon) shutdownForRestore() error {
	return d.shutdownLifecycle(true)
}

func (d *Daemon) shutdownLifecycle(promoteRestore bool) error {
	var errs []error
	lifecycleDrained := true
	ownershipDrained := true
	appliesDrained := true
	jobsDrained := true
	operationsDrained := true
	requestsDrained := true

	d.mu.Lock()
	apiSrv := d.api
	d.mu.Unlock()
	// Close admission before asking net/http to drain. Shutdown can time out and
	// Close can cancel a handler queued on the site lock; neither is enough on
	// its own because an Apply deliberately detaches from request cancellation.
	if apiSrv != nil {
		apiSrv.CloseAdmission()
	}
	d.applies.close()

	// 1. Stop taking work.
	hctx, cancel := context.WithTimeout(context.Background(), d.Config.ShutdownGrace)
	defer cancel()
	if err := d.http.Shutdown(hctx); err != nil {
		lifecycleDrained = false
		errs = append(errs, fmt.Errorf("daemon: HTTP did not drain: %w", err))
		d.http.Close()
	}
	if apiSrv != nil && !apiSrv.CloseJobs(d.Config.ShutdownGrace) {
		jobsDrained = false
		lifecycleDrained = false
		ownershipDrained = false
		errs = append(errs, fmt.Errorf("daemon: controller background jobs did not stop after %s; database and controller log left open rather than closing underneath them",
			d.Config.ShutdownGrace))
	}

	// 2. Drop live clients, then stop polling. This order matters: closing a
	//    connection releases the focus it holds, and releasing focus after the
	//    collector has stopped would touch a poller that is already gone.
	if apiSrv != nil && apiSrv.Hub != nil {
		apiSrv.Hub.Close()
	}
	if err := d.stopNeighbourReconciler(hctx); err != nil {
		lifecycleDrained = false
		ownershipDrained = false
		errs = append(errs, fmt.Errorf("daemon: neighbour reconciler did not stop: %w", err))
	}
	if c := d.collectorRef(); c != nil {
		c.Stop()
	}
	if err := d.stopCascadeEvents(hctx); err != nil {
		lifecycleDrained = false
		ownershipDrained = false
		errs = append(errs, fmt.Errorf("daemon: flush grouped topology events: %w", err))
	}

	// 3. Flush telemetry. After the collector has stopped, so nothing is still
	//    arriving, and before the database closes, so there is somewhere to put
	//    it. Skipping this loses up to five minutes of every series on every
	//    restart — a visible notch in every graph of a fleet that gets updated.
	if err := d.stopMaintainer(); err != nil {
		lifecycleDrained = false
		ownershipDrained = false
		errs = append(errs, err)
	}

	// 4. Wait for in-flight applies. An apply past APPLY has a rollback armed on
	//    the device; that timer runs whether this process exists or not, so
	//    exiting here would leave a healthy change to revert with nobody left to
	//    confirm it. This is the one shutdown step allowed to take minutes.
	if n := d.applies.inFlight(); n > 0 {
		d.Log.Warn("waiting for in-flight applies before exit; a device has a "+
			"rollback timer armed", "count", n, "budget", d.Config.ApplyDrain)
		if !d.applies.wait(d.Config.ApplyDrain) {
			appliesDrained = false
			lifecycleDrained = false
			ownershipDrained = false
			errs = append(errs, fmt.Errorf("daemon: %d apply(s) still running after "+
				"%s — a device may revert an unconfirmed change; check its config "+
				"before assuming the change landed",
				d.applies.inFlight(), d.Config.ApplyDrain))
		}
	}
	if apiSrv != nil {
		if names := apiSrv.ActiveOperations(); len(names) > 0 {
			d.Log.Warn("waiting for controller operations before closing the database",
				"operations", names, "budget", d.Config.ApplyDrain)
			if !apiSrv.WaitForOperations(d.Config.ApplyDrain) {
				operationsDrained = false
				lifecycleDrained = false
				ownershipDrained = false
				errs = append(errs, fmt.Errorf("daemon: controller operations %v still running after %s; database and controller log left open rather than closing underneath them",
					apiSrv.ActiveOperations(), d.Config.ApplyDrain))
			}
		}
	}

	// Track the complete accepted API handler, not only its router state machine.
	// The final receipt is written after TrackApply returns; closing SQLite in
	// that gap loses the only durable answer to an ambiguous POST. Queued site
	// mutations have already been woken by CloseAdmission and return no-write.
	if apiSrv != nil {
		if n := apiSrv.ActiveRequests(); n > 0 {
			d.Log.Warn("waiting for accepted API requests before closing the database",
				"count", n, "budget", d.Config.ApplyDrain)
			if !apiSrv.WaitForDrain(d.Config.ApplyDrain) {
				requestsDrained = false
				lifecycleDrained = false
				ownershipDrained = false
				errs = append(errs, fmt.Errorf("daemon: %d accepted API request(s) still running after %s; database left open rather than closing underneath them",
					apiSrv.ActiveRequests(), d.Config.ApplyDrain))
			}
		}
	}
	if lifecycleDrained && d.shutdownOps.afterRequestDrain != nil {
		if err := d.shutdownOps.afterRequestDrain(); err != nil {
			lifecycleDrained = false
			ownershipDrained = false
			errs = append(errs, fmt.Errorf("daemon: restore drain boundary: %w", err))
		}
	}
	// The root context and buffered restart can become ready together. The
	// accepted-response flag, not marker ownership alone, authorizes promotion:
	// an API failure may retain the same owned marker for safe startup cleanup.
	promoteRestore = false
	if lifecycleDrained && appliesDrained && requestsDrained && jobsDrained && operationsDrained &&
		d.restoreRestartAccepted.Load() {
		owned, err := restoreswap.OwnsUncleanIntent(d.Config.DataDir, d.restoreOwnerInstanceID)
		if err != nil {
			errs = append(errs, fmt.Errorf("daemon: inspect owned restore intent after drain: %w", err))
		} else if owned {
			promoteRestore = true
		}
	}

	// 5. Checkpoint and close the database, then zero the keys. Keys last: a
	//    checkpoint that needed to read a credential would otherwise fail on a
	//    closed keeper.
	closedPair := false
	if lifecycleDrained && appliesDrained && requestsDrained && jobsDrained && operationsDrained && d.Store != nil {
		checkpointed := true
		if err := d.checkpointStore(context.Background()); err != nil {
			checkpointed = false
			errs = append(errs, err)
		}
		storeClosed := true
		if err := d.closeStore(); err != nil {
			storeClosed = false
			errs = append(errs, err)
		}
		keysClosed := true
		if d.Keys != nil {
			if err := d.closeKeys(); err != nil {
				keysClosed = false
				errs = append(errs, err)
			}
		}
		closedPair = checkpointed && storeClosed && keysClosed
		if promoteRestore && closedPair {
			timeout := restorePromotionTimeout
			if d.shutdownOps.promotionTimeout > 0 {
				timeout = d.shutdownOps.promotionTimeout
			}
			promotionCtx, cancelPromotion := context.WithTimeout(context.Background(), timeout)
			err := d.markRestoreClean(promotionCtx)
			cancelPromotion()
			if err != nil {
				errs = append(errs, fmt.Errorf("daemon: promote controller restore after clean shutdown: %w", err))
			}
		}
	}
	if lifecycleDrained && appliesDrained && requestsDrained && jobsDrained && operationsDrained {
		errs = append(errs, d.closeControllerLog())
	}
	// A forced HTTP close is still terminal once every accepted operation and
	// background worker has drained. Release exclusive ownership in that case
	// even though the HTTP timeout remains an error and the conservative
	// shutdown path leaves the idle database handle open for inspection.
	if ownershipDrained && appliesDrained && requestsDrained && jobsDrained && operationsDrained &&
		(closedPair || !lifecycleDrained) {
		errs = append(errs, d.processLock.Close())
	}
	return errors.Join(errs...)
}

// Close releases everything without the graceful sequence. It exists for the
// error paths in Open and for tests; Serve's own shutdown is the real one.
func (d *Daemon) Close() error {
	var errs []error
	jobsDrained := true
	operationsDrained := true
	if d.api != nil {
		d.api.CloseAdmission()
	}
	d.applies.close()
	stopCtx, cancelStop := context.WithTimeout(context.Background(), 5*time.Second)
	if err := d.stopNeighbourReconciler(stopCtx); err != nil {
		errs = append(errs, fmt.Errorf("daemon: neighbour reconciler did not stop: %w", err))
	}
	cancelStop()
	if c := d.collectorRef(); c != nil {
		c.Stop()
	}
	cascadeCtx, cancelCascade := context.WithTimeout(context.Background(), 5*time.Second)
	if err := d.stopCascadeEvents(cascadeCtx); err != nil {
		errs = append(errs, fmt.Errorf("daemon: flush grouped topology events: %w", err))
	}
	cancelCascade()
	if err := d.stopMaintainer(); err != nil {
		errs = append(errs, err)
	}
	if d.http != nil {
		errs = append(errs, d.http.Close())
	}
	if d.api != nil && !d.api.CloseJobs(5*time.Second) {
		jobsDrained = false
		errs = append(errs, errors.New("daemon: controller background jobs did not stop; database and controller log left open"))
	}
	if d.api != nil && !d.api.WaitForOperations(5*time.Second) {
		operationsDrained = false
		errs = append(errs, fmt.Errorf("daemon: controller operations %v did not stop; database and controller log left open",
			d.api.ActiveOperations()))
	}
	// http.Server only tracks listeners once Serve is running, so closing the
	// server is not enough for a Daemon that was opened and never served — which
	// is every failed startup. Close it directly; already-closed is not news.
	if d.ln != nil {
		if err := d.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	storeClosed, keysClosed := d.Store == nil, d.Keys == nil
	if jobsDrained && operationsDrained && d.Store != nil {
		if err := d.Store.Close(); err != nil {
			errs = append(errs, err)
		} else {
			storeClosed = true
		}
	}
	if jobsDrained && operationsDrained && d.Keys != nil {
		if err := d.Keys.Close(); err != nil {
			errs = append(errs, err)
		} else {
			keysClosed = true
		}
	}
	if jobsDrained && operationsDrained {
		errs = append(errs, d.closeControllerLog())
		if storeClosed && keysClosed {
			errs = append(errs, d.processLock.Close())
		}
	}
	return errors.Join(errs...)
}

func (d *Daemon) closeControllerLog() error {
	d.controllerLogOnce.Do(func() {
		if d.controllerLog != nil {
			d.controllerLogErr = d.controllerLog.Close()
		}
	})
	return d.controllerLogErr
}
