package applyengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// HealthCheck decides whether an applied change is actually good. Returning an
// error means "do not confirm", and the device then reverts itself — the cheap
// failure path the APPLY→HEALTH→CONFIRM ordering exists to buy.
//
// Two hard rules, both from measurement:
//
//  1. Do NOT trust uci.apply's status. An apply that killed dnsmasq still
//     returned 0. Check the thing that matters — interfaces up, SSIDs on air, a
//     name resolving — not the call that changed it.
//  2. Do NOT use uci.get here. The client passed in is the APPLYING session,
//     because inside the confirmation window rpcd gives every new login that
//     same token, so an independent session does not exist yet. uci reads on it
//     are overlaid with its own staged delta and would bless a change that is
//     not really applied. Read RUNTIME state instead: network.interface,
//     iwinfo, hostapd, or a file.exec probe.
type HealthCheck func(ctx context.Context, verify *ubus.Client) error

// stagedCleanupTimeout bounds cleanup after the caller's apply deadline is no
// longer safe to use. uci.revert only clears this session's staged delta; it
// does not write live configuration.
const stagedCleanupTimeout = 15 * time.Second

// Engine applies plans to one device.
type Engine struct {
	// ConfirmInterval is how often uci.confirm is retried inside the window.
	ConfirmInterval time.Duration

	// RevertGrace is how long past the rollback timeout to wait before
	// verifying a revert. The device restores config a little before the
	// service is usable again — measured at ~12s between the two — so a
	// verifier that samples too eagerly misreads a good revert as a bad one.
	RevertGrace time.Duration

	// Now is injectable for tests.
	Now func() time.Time
}

// New returns an Engine with defaults drawn from measured device timing.
func New() *Engine {
	return &Engine{
		ConfirmInterval: 3 * time.Second,
		RevertGrace:     DefaultRevertGrace,
		Now:             time.Now,
	}
}

// Apply runs the full state machine against one device.
//
// applier is the session that stages and applies; it is also the ONLY session
// that may confirm. verify must produce independent sessions for reading state.
func (e *Engine) Apply(ctx context.Context, applier *ubus.Client, plan Plan, health HealthCheck) (res Result, err error) {
	res = Result{Started: e.now()}
	// Named results, so this lands on what the caller receives rather than on
	// a local that every return path discards.
	defer func() { res.Finished = e.now() }()

	if len(plan.Ops) == 0 {
		return res, errors.New("applyengine: empty plan")
	}

	// ---- PREFLIGHT ----------------------------------------------------
	if err := e.preflight(ctx, applier, plan); err != nil {
		return res, err
	}

	// What each planned option held BEFORE anything was staged.
	//
	// Read here, and only here, because the applier session has no delta yet —
	// so uci.get returns committed state rather than the overlay of our own
	// staged writes (IMPLEMENTATION §6).
	//
	// This exists to make the revert check able to tell the two states apart.
	// render emits an OpSet carrying the WHOLE section, so most of its keys are
	// unchanged by the apply — including the ownership tag, which a section we
	// already own necessarily still has after a clean revert. Comparing every
	// key therefore matched on one that could never have differed, and reported
	// a device that reverted perfectly as Unknown and Stranded.
	before := e.snapshotPlanned(ctx, applier, plan)

	// ---- STAGE --------------------------------------------------------
	// Staged only. Never commit here: uci.apply is what commits the delta
	// together with the rollback snapshot, so committing first leaves nothing
	// staged, makes the snapshot equal the new state, and silently protects
	// nothing.
	if err := e.stage(ctx, applier, plan); err != nil {
		// Batch runs every op, so a failure part-way leaves its predecessors
		// staged. Clear them, or they ride along on the next apply.
		e.discardStaged(ctx, applier, plan)
		return res, fmt.Errorf("stage: %w", err)
	}
	if err := e.verifyStaged(ctx, applier, plan); err != nil {
		_ = e.revertStaged(ctx, applier, plan)
		return res, err
	}

	// ---- APPLY --------------------------------------------------------
	// Hold the confirm window across apply→confirm: inside it the transport
	// must not re-authenticate, because a new token cannot confirm and the
	// change would revert while we believed we were recovering.
	endWindow := applier.BeginConfirmWindow()
	defer endWindow()

	timeout := plan.timeout()
	// Staging and its verification consume the caller's deadline. Check again
	// at the last safe point: once uci.apply lands, the device's rollback timer
	// runs whether this process still has enough time to confirm or verify the
	// revert. The daemon's earlier admission check is only an optimisation.
	//
	// This is also the conservative arm time. The device starts its timer while
	// servicing the RPC, so anchoring it after the response adds network/RPC
	// latency to a window the device did not grant us.
	armed := e.now()
	if budgetErr := e.requireRollbackBudget(ctx, armed, timeout); budgetErr != nil {
		endWindow()
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stagedCleanupTimeout)
		cleanupErr := e.revertStaged(cleanupCtx, applier, plan)
		cancel()
		if cleanupErr != nil {
			return res, fmt.Errorf("%w; rollback was not armed and no live configuration was written, but staged cleanup failed: %v", budgetErr, cleanupErr)
		}
		return res, fmt.Errorf("%w; staged changes were discarded, rollback was not armed, and no live configuration was written", budgetErr)
	}
	err = applier.Call(ctx, "uci", "apply", map[string]any{
		"rollback": true, "timeout": int(timeout.Seconds()),
	}, nil)
	// Every later wait is measured from the conservative arm time above.
	//
	// Both used to be anchored at "now": confirmPoll after the health check
	// returned, and awaitRevert after confirmPoll had already spent the whole
	// window. With the shipped constants that is 90s + 105s against a 180s
	// apply deadline — so on the confirm-failure path the context expired
	// inside the wait, the verification never ran, and a device that reverted
	// cleanly was reported Unknown and Stranded. Anchoring at the arm time
	// also stops the poll continuing past the point where confirm could
	// possibly work.
	if err != nil {
		_ = e.revertStaged(ctx, applier, plan)
		// status 6 here is NOT an authorization failure: uci.apply is globally
		// serialised and refuses a second armed apply while one is pending.
		var se *ubus.StatusError
		if errors.As(err, &se) && se.Status == ubus.StatusPermissionDenied {
			return res, fmt.Errorf("another apply is already armed on this device; retry after its window: %w", err)
		}
		if ubus.ReplyLost(err) {
			// The device may have applied it and armed the rollback. Nobody
			// will confirm, so see what became of it.
			endWindow()
			out := e.awaitRevert(ctx, applier, plan, armed, timeout,
				fmt.Sprintf("the answer to the apply was lost: %v", err), before, nil)
			e.discardStaged(ctx, applier, plan)
			out.Started = res.Started
			return out, nil
		}
		return res, fmt.Errorf("apply: %w", err)
	}

	// ---- HEALTH (before confirm, timer still armed) --------------------
	healthErr := e.runHealth(ctx, applier, health)
	if healthErr != nil {
		// Do nothing. Declining to confirm is the whole point of the ordering:
		// the device reverts itself and we pay nothing.
		endWindow()
		out := e.awaitRevert(ctx, applier, plan, armed, timeout,
			fmt.Sprintf("health check failed: %v", healthErr), before, nil)
		e.discardStaged(ctx, applier, plan)
		out.HealthErr = healthErr
		out.Started = res.Started
		return out, nil
	}

	// ---- CONFIRM (on the applying session, always) ---------------------
	mayHaveLanded, confirmErr := e.confirmPoll(ctx, applier, armed.Add(timeout))
	endWindow()
	if confirmErr == nil {
		res.Outcome = Applied
		res.Reason = "health passed and confirm landed"
		return res, nil
	}
	recheck := func(verify *ubus.Client) error { return e.runHealth(ctx, verify, health) }
	if !mayHaveLanded {
		recheck = nil
	}
	out := e.awaitRevert(ctx, applier, plan, armed, timeout,
		fmt.Sprintf("confirm never landed: %v", confirmErr), before, recheck)
	e.discardStaged(ctx, applier, plan)
	out.Started = res.Started
	return out, nil
}

// requireRollbackBudget is the final pre-write guard. Equality is accepted:
// with the shipped settings the exact floor is the 90-second device rollback
// window plus 15 seconds for the revert to become observable.
func (e *Engine) requireRollbackBudget(ctx context.Context, armed time.Time, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("applyengine: apply context ended after staging: %w", err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil
	}
	required := timeout + e.RevertGrace
	remaining := deadline.Sub(armed)
	if remaining >= required {
		return nil
	}
	if remaining < 0 {
		remaining = 0
	}
	return fmt.Errorf("applyengine: insufficient rollback budget after staging: %s remains, need at least %s (%s rollback + %s revert grace)",
		remaining.Round(time.Millisecond), required, timeout, e.RevertGrace)
}

// discardStaged clears the rejected delta from the applying session.
//
// A fired rollback restores /etc/config but leaves the applying session's
// staged delta in place — and uci.apply is one all-or-nothing transaction
// across everything staged. So a rejected change left staged here rides along
// on the NEXT apply from this client and silently lands, minutes later, having
// already been reported as reverted. Reproduced before this call existed.
func (e *Engine) discardStaged(ctx context.Context, applier *ubus.Client, plan Plan) {
	for _, cfg := range plan.Configs() {
		_ = applier.Call(ctx, "uci", "revert", map[string]any{"config": cfg}, nil)
	}
}

// preflight refuses to touch a device someone else is mid-edit on.
func (e *Engine) preflight(ctx context.Context, c *ubus.Client, plan Plan) error {
	dirty, err := ForeignDirtyConfigs(ctx, c)
	if err != nil {
		// Not fatal on its own: the grant may be absent on an older ACL. But
		// say so, because the gate is off.
		return fmt.Errorf("preflight: cannot check for foreign edits "+
			"(grant file.list on /tmp/.uci): %w", err)
	}
	if len(dirty) > 0 {
		return &DirtyError{Configs: dirty}
	}
	if TouchesManagementPath(plan) && !plan.AcknowledgeTraversal {
		return errors.New("preflight: this change touches the management path; " +
			"set AcknowledgeTraversal to proceed")
	}
	return nil
}

// ForeignDirtyConfigs lists configs with uncommitted LuCI/SSH edits.
//
// uci.changes is useless for this: rpcd scopes staged deltas to the calling
// session's savedir, so a foreign edit is invisible there. /tmp/.uci is the
// system savedir, and each file is named for its config. Zero-length files are
// stale leftovers and must be filtered — three were present on a device with
// exactly one real pending change.
func ForeignDirtyConfigs(ctx context.Context, c *ubus.Client) ([]string, error) {
	var out struct {
		Entries []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
			Type string `json:"type"`
		} `json:"entries"`
	}
	if err := c.Call(ctx, "file", "list", map[string]any{"path": "/tmp/.uci"}, &out); err != nil {
		var se *ubus.StatusError
		if errors.As(err, &se) && se.Status == ubus.StatusNotFound {
			return nil, nil // no savedir yet: nothing staged anywhere
		}
		return nil, err
	}
	var dirty []string
	for _, e := range out.Entries {
		if e.Size > 0 {
			dirty = append(dirty, e.Name)
		}
	}
	return dirty, nil
}

// touchesManagementPath is conservative: any change to the network config can
// move the address we are talking to.
// TouchesManagementPath reports a change to the configs that carry the path the
// controller reaches this device through.
//
// Exported so callers use THIS definition rather than writing their own. The
// daemon had its own copy briefly, with a wider set than this one had, and two
// guards that disagree about what they guard is worse than one — the operator
// gets warned about a change the engine then refuses for a different reason, or
// worse, is not warned about one it allows.
//
// `firewall` counts alongside `network`: a zone whose input policy is REJECT
// blocks the controller just as effectively as a broken interface does, and the
// zone we render for a new network defaults to exactly that.
func TouchesManagementPath(plan Plan) bool {
	for _, op := range plan.Ops {
		if op.Config == "network" || op.Config == "firewall" {
			return true
		}
		if IsUplinkSection(op.Config, op.Section) {
			return true
		}
	}
	return false
}

// UplinkSectionPrefix names the wifi-iface sections that carry a device's
// WIRELESS uplink — the 4-address station a device with no cable reaches the
// network through.
//
// It lives here rather than in render because render imports this package and
// not the other way round. The coupling is real and is pinned from the side
// that can see both: a test in internal/render asserts that the name its own
// uplinkIfaceName produces satisfies IsUplinkSection. If the naming ever
// changes, that test fails rather than this guard silently going quiet.
const UplinkSectionPrefix = "oowrt_up"

// IsUplinkSection reports whether an operation touches a wireless uplink.
//
// # Why a wifi-iface can be a management path
//
// Everything else in this gate is `network` or `firewall`, because those are
// where an operator can sever their own access — an interface renumbered, a
// zone set to REJECT. A wireless section was never in that category: an SSID
// coming or going does not move the controller's route to the device.
//
// An uplink breaks that assumption completely. On a device with no cable it IS
// the route, and the operation that removes it is an ordinary `delete` of a
// `wireless` section — so the plan reached preflight with the traversal
// acknowledgment not required and the preview showed no warning. The apply then
// lands, the station disappears, health cannot run and confirm cannot land, and
// the engine has to open a fresh session to a device it has just disconnected.
// The outcome is Unknown rather than a clean revert.
//
// That is the §5g shape exactly — a change that applies cleanly and severs the
// path — and the gate that exists so severing your own access is a decision
// rather than an accident did not fire for the one interface class that is
// always the management path.
//
// Deliberately matched on the section NAME. The alternative is a flag set by
// whoever built the plan, and a guard that depends on its caller remembering to
// set a flag is the guard that eventually does not fire.
func IsUplinkSection(config, section string) bool {
	return config == "wireless" && strings.HasPrefix(section, UplinkSectionPrefix)
}

// withLists folds list options into the values map as JSON arrays, which is how
// rpcd's uci.set expresses `list foo 'a'` / `list foo 'b'`.
//
// The alternative — a single space-joined string — is accepted and stored and
// then silently ignored by the consumer. See Op.Lists.
func withLists(values map[string]string, lists map[string][]string) map[string]any {
	out := make(map[string]any, len(values)+len(lists))
	for k, v := range values {
		out[k] = v
	}
	for k, v := range lists {
		out[k] = v
	}
	return out
}

func (e *Engine) stage(ctx context.Context, c *ubus.Client, plan Plan) error {
	calls := make([]ubus.Invocation, 0, len(plan.Ops))
	for _, op := range plan.Ops {
		args := map[string]any{"config": op.Config}
		switch op.Kind {
		case OpAdd:
			if op.Patch {
				return errors.New("patch operation cannot add a section")
			}
			args["type"] = op.Type
			if op.Name != "" {
				args["name"] = op.Name
			}
			args["values"] = withLists(withOwnership(op.Values), op.Lists)
		case OpSet:
			if op.Patch && invalidPatchSet(op) {
				return errors.New("patch operation must be an option-only set without an ownership marker")
			}
			args["section"] = op.Section
			values := op.Values
			if !op.Patch {
				values = withOwnership(values)
			}
			args["values"] = withLists(values, op.Lists)
		case OpDelete:
			if op.Patch {
				return errors.New("patch marker is valid only on set operations")
			}
			args["section"] = op.Section
			if op.Option != "" {
				args["option"] = op.Option
			}
		default:
			return fmt.Errorf("unknown op kind %q", op.Kind)
		}
		calls = append(calls, ubus.Invocation{
			Object: "uci", Method: string(op.Kind), Args: args})
	}
	results, err := c.Batch(ctx, calls)
	if err != nil {
		return err
	}
	for i, r := range results {
		if r.Err != nil {
			return fmt.Errorf("op %d (%s %s): %w", i, plan.Ops[i].Kind, plan.Ops[i].Config, r.Err)
		}
	}
	return nil
}

// invalidPatchSet reports a Set that would adopt a foreign section or change
// the options that identify it. A ports list is allowed: that is how VLAN 1
// membership changes without the controller owning the bridge-vlan. device,
// vlan, local and the ownership marker are not.
func invalidPatchSet(op Op) bool {
	if op.Section == "" || op.Type != "" || op.Name != "" {
		return true
	}
	if len(op.Values) == 0 && len(op.Lists) == 0 {
		return true
	}
	for option := range op.Values {
		if option == OwnershipTag || option == ".type" || option == ".name" {
			return true
		}
	}
	for option, values := range op.Lists {
		if op.Config != "network" || option != "ports" {
			return true
		}
		if values == nil {
			return true
		}
	}
	return false
}

// withOwnership stamps every section we create or wholly manage. The only Set
// that bypasses it carries Op.Patch: a validated option-level update to an
// existing section that deliberately remains operator-owned.
func withOwnership(v map[string]string) map[string]string {
	out := make(map[string]string, len(v)+1)
	for k, val := range v {
		out[k] = val
	}
	out[OwnershipTag] = "1"
	return out
}

// verifyStaged checks the device staged what we asked, before we make it live.
func (e *Engine) verifyStaged(ctx context.Context, c *ubus.Client, plan Plan) error {
	var out struct {
		Changes map[string][]any `json:"changes"`
	}
	if err := c.Call(ctx, "uci", "changes", struct{}{}, &out); err != nil {
		return fmt.Errorf("verify staged: %w", err)
	}
	want := map[string]bool{}
	for _, cfg := range plan.Configs() {
		want[cfg] = true
		if len(out.Changes[cfg]) == 0 {
			return fmt.Errorf("verify staged: nothing staged for %q; refusing to apply", cfg)
		}
	}
	// apply commits EVERYTHING staged on this session, so an extra config in
	// the delta would be applied too. Refuse rather than carry it along.
	for cfg := range out.Changes {
		if !want[cfg] {
			return fmt.Errorf("verify staged: unexpected staged changes for %q; "+
				"apply is all-or-nothing and would commit them too", cfg)
		}
	}
	return nil
}

func (e *Engine) revertStaged(ctx context.Context, c *ubus.Client, plan Plan) error {
	var errs []error
	for _, cfg := range plan.Configs() {
		if err := c.Call(ctx, "uci", "revert", map[string]any{"config": cfg}, nil); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", cfg, err))
		}
	}
	return errors.Join(errs...)
}

// runHealth runs the caller's check while the rollback timer is still armed.
//
// It deliberately hands over the APPLYING session, because inside the window
// there is no other one to hand over: rpcd returns the applying token to every
// new login until the timer resolves. Attempting to "get a fresh session" here
// yields the same session and — if you then tidy it up — destroys the only
// thing that can confirm. That is not theoretical; it is what this engine did
// before, and it turned a healthy apply into a revert.
//
// The consequence for callers is in HealthCheck's doc: inside the window, check
// RUNTIME state (network.interface, iwinfo, hostapd, an exec probe), never
// uci.get, because uci reads are overlaid with this session's own staged delta
// and will happily confirm a change that is not really there.
func (e *Engine) runHealth(ctx context.Context, applier *ubus.Client, health HealthCheck) error {
	if health == nil {
		return nil
	}
	return health(ctx, applier)
}

// confirmPoll retries uci.confirm until it lands or the window closes.
//
// Always on the applying session. Reconnecting the socket is fine; the token,
// not the connection, is what confirm is bound to.
//
// A failure can still be a success: when the reply to a confirm is lost, the
// device has taken it, and answers the next one with "no data" because nothing
// is armed any more. mayHaveLanded reports that, for the caller to settle by
// looking once the window is over.
func (e *Engine) confirmPoll(ctx context.Context, applier *ubus.Client, deadline time.Time) (mayHaveLanded bool, _ error) {
	var last error
	noReply := false
	for e.now().Before(deadline) {
		err := applier.Call(ctx, "uci", "confirm", struct{}{}, nil)
		if err == nil {
			return false, nil
		}
		last = err
		// A wrong-session confirm returns status 6 and does NOT cancel the
		// timer; there is no recovery, so stop early rather than burn the
		// window on a call that cannot succeed.
		var se *ubus.StatusError
		if errors.As(err, &se) && se.Status == ubus.StatusPermissionDenied {
			return false, fmt.Errorf("confirm refused: not the applying session (%w)", err)
		}
		if se != nil && se.Status == ubus.StatusNoData {
			return noReply, fmt.Errorf("the device has no change waiting to be confirmed (%w)", err)
		}
		// Any answer, and a request that was never delivered, prove nothing.
		noReply = noReply || ubus.ReplyLost(err)
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(e.ConfirmInterval):
		}
	}
	if last == nil {
		last = errors.New("window expired")
	}
	return false, last
}

// awaitRevert waits out the timer and then checks, from a fresh session,
// whether the device actually reverted.
//
// It assumes nothing. An rpcd restart inside the window destroys the timer, so
// "we did not confirm" does not imply "it reverted" — that is the Unknown
// outcome, and it is the only alarming one.
//
// recheck is given when the confirm may have been taken after all: a change
// that is still there past the deadline, and passes it, was.
func (e *Engine) awaitRevert(ctx context.Context, applier *ubus.Client, plan Plan, armed time.Time, timeout time.Duration, reason string, before preApply, recheck func(*ubus.Client) error) Result {
	res := Result{Started: e.now(), Reason: reason}

	// What is LEFT of the device's window, not another whole one. On the
	// confirm-failure path the poll has already spent it, so verification runs
	// immediately instead of waiting past the caller's deadline and never
	// running at all.
	if wait := armed.Add(timeout + e.RevertGrace).Sub(e.now()); wait > 0 {
		select {
		case <-ctx.Done():
			res.Outcome = Unknown
			res.Stranded = true
			res.Reason = reason + " (and the wait was cancelled before verification)"
			res.Finished = e.now()
			return res
		case <-time.After(wait):
		}
	}

	// A rollback restarts the network, so the first look may fail. One lost
	// answer must not turn a clean revert into an alarm.
	var (
		verify   *ubus.Client
		state    planState
		checked  bool
		checkErr error
	)
	for attempt := 1; ; attempt++ {
		var err error
		if verify, err = applier.FreshSession(ctx); err == nil {
			state, checked, checkErr = planStillApplied(ctx, verify, plan, before)
			if checkErr == nil {
				break
			}
			err = checkErr
		}
		if attempt < verifyAttempts && ctx.Err() == nil {
			if verify != nil {
				verify.Close()
			}
			select {
			case <-ctx.Done():
			case <-time.After(e.ConfirmInterval):
			}
			continue
		}
		if verify != nil {
			break // it answered the login; report what it could not tell
		}
		res.Outcome = Unknown
		res.Stranded = true
		res.Reason = fmt.Sprintf("%s; could not open a session to verify the revert: %v", reason, err)
		res.Finished = e.now()
		return res
	}
	// Close, NOT Destroy. While any rollback is armed anywhere on the device —
	// including one belonging to a second controller or a LuCI apply — rpcd
	// hands every new login the APPLYING session's token, and we cannot tell
	// from here whose it is. Destroying it would revert a third party's change.
	// A lingering token costs 300s of idle timeout; the alternative costs
	// somebody else's config.
	defer verify.Close()

	res.Finished = e.now()
	switch {
	case checkErr == nil && !checked:
		res.Outcome = Unknown
		res.Stranded = true
		res.Reason = reason + "; nothing this plan changes could be read " +
			"beforehand, so the revert could not be confirmed"
	case checkErr != nil:
		res.Outcome = Unknown
		res.Stranded = true
		res.Reason = fmt.Sprintf("%s; could not verify: %v", reason, checkErr)
	case state.differs != "":
		res.Outcome = Unknown
		res.Stranded = true
		res.Reason = reason + "; " + state.differs
	case state.every && recheck != nil && !verify.Shared():
		if err := recheck(verify); err != nil {
			res.Outcome = Unknown
			res.Stranded = true
			res.HealthErr = err
			what := fmt.Sprintf("it is not healthy: %v", err)
			if ctx.Err() != nil {
				what = "its health could not be checked again in time"
			}
			res.Reason = fmt.Sprintf("%s; the change is STILL PRESENT and %s. It will not revert by "+
				"itself; reverse it by applying the previous model", reason, what)
			break
		}
		res.Outcome = Applied
		res.Reason = "health passed and the device kept the change; its answer to the confirm was lost"
	case state.every:
		res.Outcome = Unknown
		res.Stranded = true
		res.Reason = reason + "; the change is STILL PRESENT and was not shown to be confirmed. " +
			"It will not revert by itself; reverse it by applying the previous model"
	default:
		res.Outcome = Reverted
		res.Reason = reason + "; the device reverted itself"
	}
	return res
}

// verifyAttempts bounds how often awaitRevert looks again after a failed read,
// ConfirmInterval apart. The caller's deadline ends it sooner.
const verifyAttempts = 6

// probe is one place where a planned change can be seen on the device.
type probe struct{ config, section, option string }

// planned lists what the plan leaves behind at each probe. A deleted option, or
// a deleted section (option ""), leaves nothing.
func planned(plan Plan) map[probe]string {
	out := map[probe]string{}
	for _, op := range plan.Ops {
		section := op.Section
		if section == "" {
			section = op.Name
		}
		if section == "" {
			continue
		}
		if op.Kind == OpDelete && op.Option == "" {
			for at := range out {
				if at.config == op.Config && at.section == section {
					delete(out, at)
				}
			}
		}
		if op.Kind == OpDelete {
			out[probe{op.Config, section, op.Option}] = ""
			continue
		}
		delete(out, probe{op.Config, section, ""})
		for option, value := range op.Values {
			at := probe{op.Config, section, option}
			if out[at] = strconv.Quote(value); value == "" {
				out[at] = "" // uci removes an option set to nothing
			}
		}
		for option, values := range op.Lists {
			out[probe{op.Config, section, option}] = listValue(values)
		}
	}
	return out
}

// Lists and scalars are different UCI types, even with one equal item.
func listValue(values []string) string {
	if len(values) == 0 {
		return "" // Empty lists remove the option.
	}
	encoded, _ := json.Marshal(values)
	return string(encoded)
}

// look reads one probe. rpcd answers a missing option, and a missing section,
// with status 0 and an empty body (measured 2026-08-17, IMPLEMENTATION §14);
// other builds may answer with a status. Both read as "".
func look(ctx context.Context, c *ubus.Client, at probe) (string, error) {
	args := map[string]any{"config": at.config, "section": at.section}
	if at.option != "" {
		args["option"] = at.option
	}
	var got struct {
		Value  any            `json:"value"`
		Values map[string]any `json:"values"`
	}
	if err := c.Call(ctx, "uci", "get", args, &got); err != nil {
		var se *ubus.StatusError
		if errors.As(err, &se) && (se.Status == ubus.StatusNotFound || se.Status == ubus.StatusNoData) {
			return "", nil
		}
		return "", err
	}
	if at.option == "" {
		if len(got.Values) > 0 {
			return "present", nil
		}
		return "", nil
	}
	switch v := got.Value.(type) {
	case string:
		return strconv.Quote(v), nil
	case []any:
		parts := make([]string, len(v))
		for i := range v {
			parts[i] = fmt.Sprint(v[i])
		}
		return listValue(parts), nil
	}
	return "", nil
}

// preApply is what each probe held before anything was staged. A missing entry
// means the read failed.
type preApply map[probe]string

// snapshotPlanned records the committed value at every probe, so the revert
// check can tell which of them carry information.
//
// Errors are recorded as absence-of-entry rather than failing the apply: a
// snapshot is an aid to the verdict, not a precondition for applying.
func (e *Engine) snapshotPlanned(ctx context.Context, c *ubus.Client, plan Plan) preApply {
	out := preApply{}
	for at := range planned(plan) {
		if value, err := look(ctx, c, at); err == nil {
			out[at] = value
		}
	}
	return out
}

// planState is what a look at the device found of a plan. The zero value means
// that everything is back to what it was.
type planState struct {
	every bool
	// differs says how the device holds neither all of the plan nor what was
	// there before. It names options, never values.
	differs string
}

// planStillApplied checks every distinguishing probe. Unchanged ownership
// tags cannot distinguish a kept plan from a revert; unreadable baselines
// cannot either. Nothing checked must not read as reverted.
func planStillApplied(ctx context.Context, verify *ubus.Client, plan Plan, before preApply) (state planState, checked bool, _ error) {
	wants := planned(plan)
	var probes []probe
	for at := range wants {
		probes = append(probes, at)
	}
	sort.Slice(probes, func(i, j int) bool { return probeName(probes[i]) < probeName(probes[j]) })
	kept, back := 0, 0
	var differ []string
	for _, at := range probes {
		prev, known := before[at]
		if !known || prev == wants[at] {
			continue
		}
		value, err := look(ctx, verify, at)
		if err != nil {
			return planState{}, checked, err
		}
		checked = true
		switch value {
		case wants[at]:
			kept++
			continue
		case prev:
			back++
		}
		differ = append(differ, probeName(at))
	}
	switch {
	case kept > 0 && len(differ) > 0:
		state.differs = "only part of the change is STILL PRESENT. It will not revert by itself; " +
			"reverse it by applying the previous model. Not as planned: " + strings.Join(differ, ", ")
	case kept > 0:
		state.every = true
	case back == 0 && len(differ) > 0:
		// Neither value: somebody edited it since, or the device stores it
		// differently. A rollback restores whole files, so one option that is
		// back shows the revert, and nothing here does.
		state.differs = "the device holds neither the change nor what was there before, so the revert " +
			"could not be confirmed. Check on the device: " + strings.Join(differ, ", ")
	}
	return state, checked, nil
}

func probeName(at probe) string {
	return strings.TrimSuffix(at.config+"."+at.section+"."+at.option, ".")
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}
