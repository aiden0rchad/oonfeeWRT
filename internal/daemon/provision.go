package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/api"
	"github.com/aiden0rchad/oonfeewrt/internal/applyengine"
	"github.com/aiden0rchad/oonfeewrt/internal/capability"
	"github.com/aiden0rchad/oonfeewrt/internal/model"
	"github.com/aiden0rchad/oonfeewrt/internal/reconcile"
	"github.com/aiden0rchad/oonfeewrt/internal/render"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
	"github.com/aiden0rchad/oonfeewrt/internal/ubus"
)

// Provisioning: turning the site model into config on devices.
//
// Two entry points, and the split between them is the whole point of the
// pending-changes flow. Preview reads every device and reports what WOULD
// change, touching nothing. Apply executes what Preview described. An operator
// sees the second only after reading the first.
//
// Nothing here re-derives intent. The site model is the intent, internal/render
// turns it into UCI, internal/reconcile diffs and applies it, and this file is
// only the ordering and the fan-out across a fleet.

// previewTimeout bounds a whole preview. It reads every adopted device, and a
// device that has gone away must not hold the screen open indefinitely.
const previewTimeout = 60 * time.Second

// Preview reports what applying the site model would change, per device.
//
// A paused device is not contacted: its row says it is paused and a fleet
// apply leaves it out. includePaused names paused devices the operator
// selected by hand, which are planned like any other; an apply that selects
// one must have been previewed with it included, or its token will not match.
func (d *Daemon) Preview(ctx context.Context, includePaused []int64) (*api.PreviewResult, error) {
	ctx, cancel := context.WithTimeout(ctx, previewTimeout)
	defer cancel()
	state, err := d.buildPreview(ctx, includePaused)
	if err != nil {
		return nil, err
	}
	return state.result, nil
}

// errPreviewPaused is bound into a skipped row's fingerprint, so resuming the
// device between preview and apply makes the preview stale.
var errPreviewPaused = errors.New("polling of this device is paused; it was not contacted")

func (d *Daemon) buildPreview(ctx context.Context, includePaused []int64) (*previewState, error) {
	site, err := d.Store.Site(ctx)
	if err != nil {
		return nil, err
	}
	siteFingerprint, err := siteStateFingerprint(site)
	if err != nil {
		return nil, err
	}
	devices, err := d.Store.Devices(ctx)
	if err != nil {
		return nil, err
	}
	out := &api.PreviewResult{SiteName: site.Name, Devices: []api.DevicePreview{}}
	state := &previewState{
		result: out, site: site, devices: applyOrder(configurableDevices(devices)),
		siteFingerprint: siteFingerprint, planFingerprints: map[int64]string{},
	}

	// Site-level validation first. A bad site model produces one clear error
	// here instead of the same confusing failure once per device.
	for _, e := range site.Validate() {
		out.SiteErrors = append(out.SiteErrors, e.Error())
	}
	if len(out.SiteErrors) == 0 {
		problems, err := d.Store.PolicyMACScopeProblems(ctx, site)
		if err != nil {
			return nil, err
		}
		for _, problem := range problems {
			out.SiteErrors = append(out.SiteErrors, problem.Error())
		}
	}
	if len(out.SiteErrors) == 0 {
		for _, dev := range state.devices {
			if !dev.Adopted() {
				continue
			}
			if dev.Paused() && !slices.Contains(includePaused, dev.ID) {
				// Nothing automatic contacts a paused device, and a fleet-wide
				// preview is not a request about this one.
				fingerprint, err := planStateFingerprint(siteFingerprint, dev, nil, nil, errPreviewPaused)
				if err != nil {
					return nil, err
				}
				out.Devices = append(out.Devices, api.DevicePreview{
					DeviceID: dev.ID, Name: dev.Name, Role: dev.Role,
					Functions: deviceFunctions(dev).Strings(), Changes: []api.Change{},
					Paused: true,
				})
				state.planFingerprints[dev.ID] = fingerprint
				continue
			}
			view, fingerprint, err := d.previewDeviceBound(ctx, site, siteFingerprint, dev)
			if err != nil {
				return nil, err
			}
			out.Devices = append(out.Devices, view)
			state.planFingerprints[dev.ID] = fingerprint
		}
	}
	state.fleetFingerprint, err = fleetStateFingerprint(state.devices)
	if err != nil {
		return nil, err
	}
	out.PreviewToken, err = previewToken(d.Keys, siteFingerprint, state.fleetFingerprint,
		state.planFingerprints, state.devices)
	if err != nil {
		return nil, err
	}
	return state, nil
}

// previewDevice plans one device, converting every failure into a reported
// state rather than an error that would hide the rest of the fleet.
//
// A device that is unreachable during a preview is a fact the operator needs —
// applying to the others is usually still right — so it becomes a row that says
// so, not a 502 for the whole screen.
func (d *Daemon) previewDevice(ctx context.Context, site model.Site, dev *store.Device) api.DevicePreview {
	siteFingerprint, err := siteStateFingerprint(site)
	if err != nil {
		return api.DevicePreview{DeviceID: dev.ID, Name: dev.Name, Error: err.Error()}
	}
	p, _, err := d.previewDeviceBound(ctx, site, siteFingerprint, dev)
	if err != nil {
		p.Error = err.Error()
	}
	return p
}

func (d *Daemon) previewDeviceBound(ctx context.Context, site model.Site,
	siteFingerprint string, dev *store.Device) (api.DevicePreview, string, error) {
	functions := deviceFunctions(dev)
	p := api.DevicePreview{DeviceID: dev.ID, Name: dev.Name,
		Role: dev.Role, Functions: functions.Strings(), Changes: []api.Change{}}
	var owned []store.OwnedSection
	var err error
	if d.Store != nil {
		owned, err = d.Store.OwnedSections(ctx, dev.ID)
		if err != nil {
			p.Error = "could not read the controller's ownership record"
			fp, hashErr := planStateFingerprint(siteFingerprint, dev, nil, nil, err)
			return p, fp, hashErr
		}
	}
	finish := func(plan *reconcile.DevicePlan, planErr error) (api.DevicePreview, string, error) {
		fp, hashErr := planStateFingerprint(siteFingerprint, dev, owned, plan, planErr)
		return p, fp, hashErr
	}
	if dev.FunctionError != "" {
		p.Error = dev.FunctionError
		return finish(nil, fmt.Errorf("%s", dev.FunctionError))
	}
	if !dev.Configurable() {
		p.Error = "this device is monitor-only and cannot receive site configuration"
		if dev.ManagementModeError != "" {
			p.Error = dev.ManagementModeError
		}
		return finish(nil, fmt.Errorf("%s", p.Error))
	}

	caps, err := deviceCaps(dev)
	if err != nil {
		p.Error = err.Error()
		return finish(nil, err)
	}
	c, err := d.Connect(ctx, dev)
	if err != nil {
		planErr := fmt.Errorf("could not reach this device: %w", err)
		p.Error = planErr.Error()
		return finish(nil, planErr)
	}
	defer c.Close()

	r := reconcile.New(d.Store)
	plan, err := r.PlanDevice(ctx, c, site, renderDevice(dev), caps)
	if err != nil {
		p.Error = err.Error()
		return finish(nil, err)
	}

	p.Changes = summarise(plan)
	p.Blocked = plan.Blocked()
	p.TouchesTraversal = touchesTraversal(plan)
	for _, cf := range plan.Report.Conflicts {
		p.Conflicts = append(p.Conflicts,
			fmt.Sprintf("%s.%s: %s", cf.Config, cf.Section, cf.Reason))
	}
	p.Omitted, p.Cautions, p.Undetermined = splitOmissions(plan.Report.Omissions)
	for _, w := range plan.Report.Warnings {
		p.DriverDefects = append(p.DriverDefects, api.DriverDefect{
			WLAN: w.WLAN, DefectID: w.DefectID, Summary: w.Summary,
			Detail: w.Detail, Confidence: w.Confidence, Severity: w.Severity,
			Mitigation: w.Mitigation, Source: w.Source,
		})
	}
	for _, dr := range plan.Drift {
		p.Drift = append(p.Drift, dr.String())
	}
	ssidOf := map[int]string{}
	for _, w := range site.WLANs {
		ssidOf[w.ID] = w.SSID
	}
	for _, ov := range site.Overrides[dev.ID] {
		p.Deviations = append(p.Deviations, ov.Describe(ssidOf[ov.WLANID]))
	}
	sort.Strings(p.Deviations)

	if needsExplanation(p) {
		p.CapabilityCause = d.recentCapabilityLoss(ctx, dev.ID)
	}
	return finish(plan, nil)
}

// needsExplanation reports whether this row has something a recent capability
// change might account for.
//
// A named predicate rather than an inline condition because the tempting
// simplification — always attach the last change — is wrong, and wrong in a way
// that looks like an improvement. A device whose plan is clean does not need to
// be told its radio list changed last week; that is noise on the one screen
// where noise costs most, since it is the screen someone reads immediately
// before writing to their network.
func needsExplanation(p api.DevicePreview) bool {
	return len(p.Omitted) > 0 || p.Blocked || len(p.Conflicts) > 0
}

// summarise renders a plan's operations as lines an operator can read.
//
// Deliberately not a raw op dump: "add wifi-iface oowrt_wlan3_radio0" tells
// someone what changed, and a JSON blob of forty UCI options does not.
func summarise(p *reconcile.DevicePlan) []api.Change {
	out := make([]api.Change, 0, len(p.Plan.Ops))
	for _, op := range p.Plan.Ops {
		c := api.Change{Config: op.Config, Section: op.Section, Option: op.Option}
		switch op.Kind {
		case applyengine.OpAdd:
			c.Action = "create"
		case applyengine.OpSet:
			c.Action = "update"
		case applyengine.OpDelete:
			c.Action = "remove"
		default:
			c.Action = string(op.Kind)
		}
		// The passphrase is never put in a preview. An operator who wants to
		// check it can look at the WLAN; a diff screen is exactly the kind of
		// thing that ends up in a screenshot in a support thread.
		keys := make([]string, 0, len(op.Values)+len(op.Lists))
		seen := map[string]bool{}
		for k := range op.Values {
			if k == "key" || k == "wpa_psk" {
				continue
			}
			seen[k] = true
			keys = append(keys, k)
		}
		for k := range op.Lists {
			if seen[k] {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		c.Options = keys
		if _, hasKey := op.Values["key"]; hasKey {
			c.TouchesKey = true
		}
		out = append(out, c)
	}
	return out
}

// ApplySite pushes the site model to the fleet.
//
// Serial, in dependency order, aborting on the first failure — IMPLEMENTATION
// §6. Serial rather than parallel because a failure part-way through a parallel
// fan-out leaves an operator with no idea which devices took the change, and
// because the gateway must be last: it is the path the controller's own traffic
// takes to reach everything else, so breaking it first would strand the rest of
// the queue mid-apply with rollback timers armed and nobody able to confirm.
func (d *Daemon) ApplySite(ctx context.Context, req api.ApplyRequest) (*api.ApplyResult, error) {
	if req.PreviewToken == "" {
		return nil, api.ErrPreviewRequired
	}
	preflightCtx, cancel := context.WithTimeout(ctx, previewTimeout)
	// Paused devices the request names are planned like any other: selecting
	// one by hand is the operator asking for it.
	state, err := d.buildPreview(preflightCtx, req.DeviceIDs)
	cancel()
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(req.PreviewToken),
		[]byte(state.result.PreviewToken)) != 1 {
		return nil, api.ErrPreviewStale
	}
	if len(state.result.SiteErrors) > 0 {
		return nil, fmt.Errorf("the site model is not valid: %s", state.result.SiteErrors[0])
	}
	want := map[int64]bool{}
	for _, id := range req.DeviceIDs {
		want[id] = true
	}
	previewed := make(map[int64]api.DevicePreview, len(state.result.Devices))
	fullFleet := 0
	for _, row := range state.result.Devices {
		previewed[row.DeviceID] = row
		if !row.Paused {
			fullFleet++
		}
	}
	// A paused row was not contacted and has no plan; no apply writes to it.
	// The operator left it out by pausing it, so it is not a partial fleet.
	skip := func(dev *store.Device) bool {
		return !dev.Adopted() || (len(want) > 0 && !want[dev.ID]) || previewed[dev.ID].Paused
	}
	if len(want) > 0 {
		for id := range want {
			if _, ok := previewed[id]; !ok {
				return nil, fmt.Errorf("device %d was not part of this adopted-fleet preview; nothing was written", id)
			}
		}
		if len(want) < fullFleet && !req.AcknowledgePartialFleet {
			return nil, fmt.Errorf("the selected apply skips %d adopted device(s); acknowledge the partial-fleet risk or apply the full fleet; nothing was written",
				fullFleet-len(want))
		}
	}
	for _, row := range state.result.Devices {
		if len(want) > 0 && !want[row.DeviceID] {
			continue
		}
		if row.Error != "" {
			return nil, fmt.Errorf("preflight failed for %s: %s; nothing was written",
				row.Name, row.Error)
		}
		if row.Blocked || len(row.Conflicts) > 0 {
			reason := "the plan is blocked by an ownership conflict"
			if len(row.Conflicts) > 0 {
				reason = row.Conflicts[0]
			}
			return nil, fmt.Errorf("preflight failed for %s: %s; nothing was written",
				row.Name, reason)
		}
		if row.TouchesTraversal && !req.AcknowledgeTraversal {
			return nil, fmt.Errorf("preflight failed for %s: this change edits its network or firewall configuration, which carries the path the controller reaches it through; acknowledge the traversal risk and apply again; nothing was written",
				row.Name)
		}
		if len(row.Cautions) > 0 && !req.AcknowledgeCautions {
			return nil, fmt.Errorf("preflight caution for %s: %s; acknowledge the caution and apply again; nothing was written",
				row.Name, row.Cautions[0])
		}
		if !req.AcknowledgeDriverRisk {
			for _, defect := range row.DriverDefects {
				if defect.WLAN != "" && defect.Severity == "radio-death" {
					return nil, fmt.Errorf("preflight failed for %s: %s can take the radio down and may not be recoverable by rollback; acknowledge the driver risk and apply again, or change the WLAN setting; nothing was written",
						row.Name, defect.Summary)
				}
			}
		}
	}
	operationOrdinals := map[int64]int{}
	if req.OperationID != "" {
		devices := []store.ApplyOperationDevice{}
		for _, dev := range state.devices {
			if skip(dev) {
				continue
			}
			operationOrdinals[dev.ID] = len(devices)
			devices = append(devices, store.ApplyOperationDevice{
				DeviceID: dev.ID, DeviceMAC: dev.MAC, DeviceName: dev.Name,
				Changes: len(previewed[dev.ID].Changes),
			})
		}
		if err := d.Store.InitializeApplyOperationDevices(ctx, req.OperationID, devices); err != nil {
			return nil, fmt.Errorf("could not initialize durable apply device status: %w", err)
		}
	}

	out := &api.ApplyResult{Devices: []api.DeviceApply{}}
	// wrote is set once a device of this apply may have been written.
	wrote := false
	err = d.trackFleet(ctx, func(runCtx context.Context) error {
		for _, dev := range state.devices {
			if skip(dev) {
				continue
			}
			expected, ok := state.planFingerprints[dev.ID]
			if !ok {
				return api.ErrPreviewStale
			}
			if len(previewed[dev.ID].Changes) > 0 && d.Config.ApplyDrain < applyengine.MinApplyBudget() {
				reason := fmt.Sprintf("not enough apply-drain budget remains to start %s safely: a rollback-confirm cycle needs at least %s",
					dev.Name, applyengine.MinApplyBudget())
				out.Devices = append(out.Devices, api.DeviceApply{
					DeviceID: dev.ID, Name: dev.Name, Outcome: "error", Reason: reason,
				})
				out.Aborted, out.AbortedAfter = true, dev.Name
				break
			}
			if len(previewed[dev.ID].Changes) > 0 && d.applies.isClosing() {
				// The device before this one was seen through to its end.
				reason := "the controller is stopping; nothing was written to this device"
				out.Devices = append(out.Devices, api.DeviceApply{DeviceID: dev.ID, Name: dev.Name, Outcome: "error", Reason: reason})
				out.Aborted, out.AbortedAfter = true, dev.Name
				break
			}
			res, applyErr := d.applyDeviceBoundOperation(runCtx, state.site, dev,
				req.AcknowledgeTraversal, state.siteFingerprint,
				state.fleetFingerprint, expected, req.OperationID,
				operationOrdinals[dev.ID])
			if errors.Is(applyErr, api.ErrPreviewStale) && len(out.Devices) == 0 {
				return applyErr
			}
			if api.IsRouterWriteRefusal(applyErr) {
				if !wrote {
					return applyErr
				}
				// The API token went after an earlier device took its change.
				// That device keeps it, and the queue stops here as it does
				// on a failure; nothing was written to this device.
				out.Aborted, out.AbortedAfter = true, out.Devices[len(out.Devices)-1].Name
				out.Devices = append(out.Devices, res)
				break
			}
			out.Devices = append(out.Devices, res)
			wrote = wrote || res.Changes > 0
			if res.Outcome != string(applyengine.Applied) {
				// First failure stops the queue. Continuing would apply a
				// half-consistent site — some APs on the new SSID, some on the old.
				out.Aborted = true
				out.AbortedAfter = dev.Name
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if out.Aborted {
		started := map[int64]bool{}
		for _, row := range out.Devices {
			started[row.DeviceID] = row.Changes > 0 || row.Outcome == string(applyengine.Applied)
		}
		for _, dev := range state.devices {
			if !skip(dev) && !started[dev.ID] && len(previewed[dev.ID].Changes) > 0 {
				out.Remaining = append(out.Remaining, api.RemainingDevice{DeviceID: dev.ID, Name: dev.Name})
			}
		}
	}

	// An apply that reconfigures a BSS restarts it, and a restarted BSS comes
	// back with an empty 802.11k neighbour list. Measured on the reference
	// hardware: `wifi reload` cleared the list on the BSS whose section had
	// changed and left the untouched BSS on the same radio holding its own, so
	// this cannot be predicted from the plan — only re-read.
	//
	// Detached from the request's context because it must outlive the HTTP
	// response, and quietly: an operator applied a site model, and a warning
	// about neighbour lists would read as though their apply had failed. The
	// fifteen-minute loop is the backstop if this cycle does not land.
	d.nudgeNeighbours()

	return out, nil
}

func (d *Daemon) applyDevice(ctx context.Context, site model.Site, dev *store.Device,
	ackTraversal bool) api.DeviceApply {
	out, _ := d.applyDeviceBound(ctx, site, dev, ackTraversal, "", "", "")
	return out
}

func (d *Daemon) applyDeviceBound(ctx context.Context, site model.Site, dev *store.Device,
	ackTraversal bool, expectedSite, expectedFleet, expectedPlan string) (api.DeviceApply, error) {
	return d.applyDeviceBoundOperation(ctx, site, dev, ackTraversal, expectedSite,
		expectedFleet, expectedPlan, "", 0)
}

func (d *Daemon) applyDeviceBoundOperation(ctx context.Context, site model.Site,
	dev *store.Device, ackTraversal bool, expectedSite, expectedFleet, expectedPlan,
	operationID string, operationOrdinal int) (out api.DeviceApply, retErr error) {
	out = api.DeviceApply{DeviceID: dev.ID, Name: dev.Name}
	if !dev.Configurable() {
		retErr = fmt.Errorf("%s is monitor-only and cannot receive site configuration", dev.Name)
		if dev.ManagementModeError != "" {
			retErr = fmt.Errorf("%s: %s", dev.Name, dev.ManagementModeError)
		}
		out.Outcome, out.Reason = "error", retErr.Error()
		return out, retErr
	}
	writeBoundary := false
	defer func() {
		if operationID == "" {
			return
		}
		state := store.ApplyOperationDeviceCompleted
		if retErr != nil || out.Outcome != string(applyengine.Applied) {
			state = store.ApplyOperationDeviceFailed
		}
		writeState := store.ApplyWriteStateNone
		if writeBoundary {
			writeState = store.ApplyWriteStatePossible
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := d.Store.FinishApplyOperationDevice(persistCtx, operationID,
			operationOrdinal, state, time.Now().Unix(), out.RouterOutcome,
			out.Outcome, out.Changes, out.Reason, writeState)
		cancel()
		if err == nil {
			return
		}
		durableErr := fmt.Errorf("could not record durable device apply status: %w", err)
		if out.RouterOutcome != "" {
			out.Reason = fmt.Sprintf("router outcome was %s, but %v",
				out.RouterOutcome, durableErr)
		} else {
			out.Reason = durableErr.Error()
		}
		out.Outcome = "error"
		retErr = durableErr
	}()

	retErr = d.TrackApply(ctx, dev.ID, func(applyCtx context.Context) error {
		// Wait with the request context, not TrackApply's detached one: queued
		// work must stop if its caller goes away. Once admitted, the existing
		// apply drain semantics take over so an armed rollback is never abandoned.
		// The drain deadline also bounds the queue wait; otherwise a blocked apply
		// could outlive the shutdown budget before it even reached the device.
		waitCtx, cancelWait := context.WithCancel(ctx)
		stopDrain := context.AfterFunc(applyCtx, cancelWait)
		defer func() {
			stopDrain()
			cancelWait()
		}()
		release, err := d.deviceOps.acquire(waitCtx, dev.ID)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if applyCtx.Err() != nil {
				return applyCtx.Err()
			}
			return err
		}
		defer release()
		if expectedSite != "" {
			currentSite, err := d.Store.Site(applyCtx)
			if err != nil {
				return err
			}
			currentSiteFingerprint, err := siteStateFingerprint(currentSite)
			if err != nil {
				return err
			}
			if subtle.ConstantTimeCompare([]byte(expectedSite),
				[]byte(currentSiteFingerprint)) != 1 {
				return api.ErrPreviewStale
			}
			currentDevices, err := d.Store.Devices(applyCtx)
			if err != nil {
				return err
			}
			currentFleetFingerprint, err := fleetStateFingerprint(currentDevices)
			if err != nil {
				return err
			}
			if subtle.ConstantTimeCompare([]byte(expectedFleet),
				[]byte(currentFleetFingerprint)) != 1 {
				return api.ErrPreviewStale
			}
		}

		// ApplySite captured this row before it waited. Un-adopt may have won the
		// gate and deleted it in the meantime; reloading here prevents a stale
		// pointer from reconnecting and writing to a device no longer in the fleet.
		fresh, err := d.Store.DeviceByID(applyCtx, dev.ID)
		if err != nil {
			return fmt.Errorf("could not reload this device after waiting to apply: %w", err)
		}
		if fresh.MAC != dev.MAC {
			return fmt.Errorf("device id %d now identifies %s instead of %s; "+
				"refusing a stale apply", dev.ID, fresh.MAC, dev.MAC)
		}
		if !fresh.Adopted() {
			return fmt.Errorf("%s is no longer adopted", fresh.Name)
		}
		if fresh.FunctionError != "" {
			return fmt.Errorf("%s: %s", fresh.Name, fresh.FunctionError)
		}
		if !fresh.Configurable() {
			return fmt.Errorf("%s is monitor-only and cannot receive site configuration", fresh.Name)
		}
		dev = fresh
		out.Name = fresh.Name
		caps, err := deviceCaps(fresh)
		if err != nil {
			return err
		}

		c, err := d.Connect(applyCtx, dev)
		if err != nil {
			return fmt.Errorf("could not reach this device: %w", err)
		}
		defer c.Close()

		r := reconcile.New(d.Store)
		plan, err := r.PlanDevice(applyCtx, c, site, renderDevice(dev), caps)
		if err != nil {
			return err
		}
		if expectedPlan != "" {
			owned, err := d.Store.OwnedSections(applyCtx, dev.ID)
			if err != nil {
				return err
			}
			currentPlanFingerprint, err := planStateFingerprint(expectedSite,
				dev, owned, plan, nil)
			if err != nil {
				return err
			}
			if subtle.ConstantTimeCompare([]byte(expectedPlan),
				[]byte(currentPlanFingerprint)) != 1 {
				return fmt.Errorf("%w (%s changed before its write)",
					api.ErrPreviewStale, dev.Name)
			}
		}
		// Pass the acknowledgment down: the engine gates on it too, and a
		// preflight refusal at that depth reads as a bug rather than a policy.
		plan.Plan.AcknowledgeTraversal = ackTraversal
		if touchesTraversal(plan) && !ackTraversal {
			return fmt.Errorf("this change edits %s's network or firewall "+
				"configuration, which carries the path the controller reaches it "+
				"through. Re-run the apply with the traversal acknowledgment to "+
				"proceed — the change is applied with a rollback armed either way, "+
				"but you should know you are editing the road before driving "+
				"down it", dev.Name)
		}
		// Client provenance is observed state, not desired state, and can change
		// while a device plan is being read. Re-check it at the last controller
		// boundary before any router write so an upstream reclassification cannot
		// ride a preview that was safe only when planning began.
		problems, err := d.Store.PolicyMACScopeProblems(applyCtx, site)
		if err != nil {
			return err
		}
		if len(problems) > 0 {
			return fmt.Errorf("site policy is no longer safely renderable: %w", problems[0])
		}
		out.Changes = len(plan.Plan.Ops)
		if out.Changes > 0 {
			// Shutdown may have begun while this device waited for its gate.
			if d.applies.isClosing() {
				out.Changes = 0
				return fmt.Errorf("the controller is stopping; nothing was written to this device")
			}
			// An API token revoked or expired while this apply waited, or
			// while an earlier device was written, stops it here. Past this
			// point the device runs to its confirm or rollback.
			if err := api.CheckRouterWrite(applyCtx); err != nil {
				out.Changes = 0
				return fmt.Errorf("%w; nothing was written to %s", err, dev.Name)
			}
		}
		if operationID != "" && out.Changes > 0 {
			if err := d.Store.MarkApplyOperationDeviceApplying(applyCtx,
				operationID, operationOrdinal, time.Now().Unix()); err != nil {
				return fmt.Errorf("could not persist the device write boundary: %w", err)
			}
			writeBoundary = true
		}
		res, err := r.Apply(applyCtx, c, dev.ID, plan, healthCheck(plan))
		out.Outcome = string(res.Outcome)
		out.RouterOutcome = string(res.Outcome)
		out.Reason = res.Reason
		// An apply reconfigures the radios (or rolls them back), which is the
		// one thing the 15-minute interface cadence assumes does not happen
		// between reads. Done here, while TrackApply still quiesces this
		// device: once it returns a poll may start, and one built from the old
		// interface list and inventory would republish the withdrawn bands and
		// record a per-radio split from a half-read reconfiguration.
		if out.Changes > 0 {
			if col := d.collectorRef(); col != nil {
				col.Rediscover(dev.ID)
			}
			d.withdrawRadioEvidence(dev.ID)
		}
		if err != nil && res.Outcome == "" {
			out.Changes = 0 // refused before the device was written
		}
		return err
	})
	if retErr != nil {
		out.Outcome = "error"
		if out.Reason == "" {
			out.Reason = retErr.Error()
		}
	}
	return out, retErr
}

// healthCheck verifies the change is actually good, while the rollback timer is
// still armed.
//
// Runtime state only, never uci.get: inside the confirm window a uci read is
// overlaid with the applying session's own staged delta, so it will happily
// confirm a change that is not really on the device (IMPLEMENTATION §6). The
// BSS sections are mapped through luci-rpc.getWirelessDevices, then their SSID
// is read from hostapd and isolated bridge-port state from sysfs. The tempting
// `network.wireless status` source is unreachable through rpcd.
func healthCheck(plan *reconcile.DevicePlan) applyengine.HealthCheck {
	dhcpCheck := dhcpRuntimePlanFor(plan)
	requiredInterfaces := ownedInterfacesForPlan(plan)
	wirelessCheck := wirelessRuntimePlanFor(plan)
	// A station (a wireless uplink) joins an SSID and broadcasts none, so it
	// counts on neither side of the removed-SSID check below.
	wantSSIDs := map[string]bool{}
	for _, s := range plan.Doc.Sections {
		if s.Config == "wireless" && s.Values["ssid"] != "" && s.Values["disabled"] != "1" &&
			s.Values["mode"] != "sta" {
			wantSSIDs[s.Values["ssid"]] = true
		}
	}
	// The SSIDs this change REMOVES, so their disappearance is verified rather
	// than assumed.
	//
	// The check used to confirm only that what it wrote had appeared. An apply
	// that deleted a WLAN therefore passed on "the lan interface is up", and
	// the controller recorded the network as gone without ever asking.
	//
	// What this DOES catch: hostapd still holding a BSS it was told to drop —
	// a reload that did not happen, a section deleted from uci while the
	// running config kept it, an apply that reported success and changed
	// nothing.
	//
	// What it does NOT catch, and the comment here said otherwise until it was
	// checked: §0's actual failure. readSSIDs reads iwinfo and hostapd, which
	// is the CONTROL PLANE — the very source that lied for fourteen hours while
	// the radio beaconed fixture-cleanroom. If the firmware keeps transmitting an
	// SSID hostapd has dropped, this gate is told it is gone and agrees.
	//
	// Only a scan answers that, which is what internal/onair is for. It is
	// deliberately not wired in here: a scan takes a radio off-channel for
	// seconds inside a 90-second rollback window, and onair's own rule is that
	// Unheard is not proof of absence — so it would buy an expensive maybe.
	// The honest summary is that this closes the config-plane half of §0 and
	// leaves the firmware half to a check an operator runs.
	//
	// Read from the section's PREVIOUS values — the plan carries what the
	// device had — because a delete op names a section, not an SSID.
	goneSSIDs := map[string]bool{}
	for _, op := range plan.Plan.Ops {
		if op.Config != "wireless" || op.Option != "" {
			continue
		}
		// A section DELETED, and a section whose ssid is being CHANGED. The
		// second is the rename case and it makes the same claim: after this
		// applies, the old name is not on the air. Checking only deletes would
		// leave a renamed WLAN able to keep broadcasting its old SSID while the
		// controller recorded the new one — §0's failure with an extra step.
		switch op.Kind {
		case applyengine.OpDelete:
		case applyengine.OpSet, applyengine.OpAdd:
			if _, changing := op.Values["ssid"]; !changing {
				continue
			}
		default:
			continue
		}
		prev, ok := plan.Existing.In("wireless")[op.Section]
		if !ok {
			continue
		}
		if ssid := prev["ssid"]; ssid != "" && prev["mode"] != "sta" && !wantSSIDs[ssid] {
			// Not one we are also writing: an SSID moved between sections, or
			// kept under a new section name, is still meant to be on the air.
			goneSSIDs[ssid] = true
		}
	}
	return func(ctx context.Context, verify *ubus.Client) error {
		// Interfaces first: a change that took the network down is the failure
		// this whole mechanism exists to catch, and it is cheap to see.
		var dump struct {
			Interface []struct {
				Name string `json:"interface"`
				Up   bool   `json:"up"`
			} `json:"interface"`
		}
		if err := verify.Call(ctx, "network.interface", "dump", struct{}{}, &dump); err != nil {
			return fmt.Errorf("health: could not read interface state: %w", err)
		}
		for _, i := range dump.Interface {
			if i.Name == "lan" && !i.Up {
				return fmt.Errorf("health: the lan interface is down after this change")
			}
		}
		if err := waitForOwnedInterfaces(ctx, verify, requiredInterfaces); err != nil {
			return err
		}
		if err := waitForDHCPRuntime(ctx, verify, dhcpCheck); err != nil {
			return err
		}
		if wirelessCheck.empty() && len(goneSSIDs) == 0 {
			return nil
		}

		// Then every desired BSS, by UCI section rather than SSID set. A new BSS
		// appears asynchronously, including its bridge-port sysfs node, so the
		// mapping/status/bridge-isolation check is polled as one claim. Same-BSS
		// hostapd isolation still requires the two-client acceptance run.
		var found map[string]bool
		var wirelessErr error
		deadline := time.Now().Add(ssidSettleTimeout)
		for {
			wirelessErr = checkWirelessRuntimeOnce(ctx, verify, wirelessCheck)
			if len(goneSSIDs) != 0 {
				found = readSSIDs(ctx, verify)
			}
			if wirelessErr == nil && stillOn(found, goneSSIDs) == nil {
				return nil
			}
			if terminalWirelessRuntimeFailure(wirelessErr) {
				return wirelessErr
			}
			if time.Now().After(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}

		if lingering := stillOn(found, goneSSIDs); lingering != nil {
			return fmt.Errorf("health: after %s, hostapd is still carrying %d "+
				"SSID(s) this change removed: %v — the config no longer has "+
				"them, so letting the device revert rather than recording them "+
				"as gone (note this reads hostapd, not the air: a radio can "+
				"keep transmitting an SSID hostapd has dropped, which the "+
				"on-air check finds and this cannot)",
				ssidSettleTimeout, len(lingering), lingering)
		}
		return fmt.Errorf("%w; wireless runtime did not settle within %s",
			wirelessErr, ssidSettleTimeout)
	}
}

// ssidSettleTimeout is how long a new BSS is given to appear.
//
// Well inside the rollback window (90 s), so a device that never brings the
// SSID up still reverts on its own with time to spare.
const ssidSettleTimeout = 20 * time.Second

// readSSIDs reports every SSID the device is currently broadcasting.
//
// A radio that publishes no hostapd object is skipped rather than treated as a
// failure: a device may legitimately have a radio that is not an AP, and the
// question being asked is "is this SSID on air somewhere", not "is every radio
// doing what I expect".
func readSSIDs(ctx context.Context, c *ubus.Client) map[string]bool {
	found := map[string]bool{}
	var devs struct {
		Devices []string `json:"devices"`
	}
	if err := c.Call(ctx, "iwinfo", "devices", struct{}{}, &devs); err != nil {
		return found
	}
	for _, iface := range devs.Devices {
		var st struct {
			SSID string `json:"ssid"`
		}
		if err := c.Call(ctx, "hostapd."+iface, "get_status", struct{}{}, &st); err != nil {
			continue
		}
		if st.SSID != "" {
			found[st.SSID] = true
		}
	}
	return found
}

func missingFrom(found, want map[string]bool) []string {
	var missing []string
	for ssid := range want {
		if !found[ssid] {
			missing = append(missing, ssid)
		}
	}
	sort.Strings(missing)
	return missing
}

// touchesTraversal delegates to the apply engine's own definition.
//
// Deliberately not a second copy. This layer warns the operator before they
// click; the engine refuses mechanically at preflight. Two guards for one
// concern is reasonable defence in depth, two DEFINITIONS of it is not — they
// drift, and then the warning and the refusal disagree about which changes are
// dangerous.
func touchesTraversal(p *reconcile.DevicePlan) bool {
	return applyengine.TouchesManagementPath(p.Plan)
}

// applyOrder puts gateways last.
//
// The controller's own traffic to every other device traverses the gateway, so
// applying to it first and breaking it would strand the rest of the queue —
// mid-apply, with rollback timers armed and no way to reach them to confirm.
// Within a role, order by ID so a run is reproducible and an operator reading
// two previews can compare them.
func applyOrder(devices []*store.Device) []*store.Device {
	out := append([]*store.Device(nil), devices...)
	sort.SliceStable(out, func(i, j int) bool {
		gi := deviceFunctions(out[i]).Routes()
		gj := deviceFunctions(out[j]).Routes()
		if gi != gj {
			return !gi
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func configurableDevices(devices []*store.Device) []*store.Device {
	out := make([]*store.Device, 0, len(devices))
	for _, dev := range devices {
		// Only an explicit, valid monitor-only mode is omitted. Corrupt state
		// remains in the plan so previewDeviceBound reports it and blocks the
		// fleet instead of silently applying around a formerly managed device.
		if dev.Configurable() || dev.FunctionError != "" || dev.ManagementModeError != "" {
			out = append(out, dev)
		}
	}
	return out
}

// splitOmissions routes each omission to the list whose heading is true of it.
//
// One list under one heading was telling an operator that a layer-2 loop
// warning and a section kept in place because the device could not be read
// were both "not an error — the hardware or firmware cannot take it". The
// first describes a network that stops working; the second is the reverse of
// "left out".
//
// Split out so the routing is testable without a device, like batchVerdict and
// meshFromPackages. An unclassified omission falls to Omitted, whose heading
// asserts nothing about why.
func splitOmissions(oms []render.Omission) (omitted, cautions, undetermined []string) {
	for _, om := range oms {
		line := fmt.Sprintf("%s: %s", om.WLAN, om.Reason)
		switch om.Kind {
		case render.KindCaution:
			cautions = append(cautions, line)
		case render.KindUndetermined:
			undetermined = append(undetermined, line)
		default:
			omitted = append(omitted, line)
		}
	}
	return omitted, cautions, undetermined
}

// deviceCaps decodes the capability record the probe stored at adoption.
//
// A device with no readable record is refused rather than rendered with
// assumed capabilities: render gates options on what the probe found, and
// treating "we do not know" as "everything works" is how a device gets sent
// options its hostapd rejects.
func deviceCaps(dev *store.Device) (*capability.Registry, error) {
	if dev.CapsJSON == "" || dev.CapsJSON == "{}" {
		return nil, fmt.Errorf("this device has no capability record; "+
			"re-adopt %s so its radios and features are probed", dev.Name)
	}
	var caps capability.Registry
	if err := json.Unmarshal([]byte(dev.CapsJSON), &caps); err != nil {
		return nil, fmt.Errorf("this device's capability record is unreadable: %w", err)
	}
	return &caps, nil
}

// stillOn reports the SSIDs that should have stopped and have not.
//
// The mirror of missingFrom, and the half that was absent. Both read the same
// snapshot of what the radios are actually carrying.
func stillOn(found, gone map[string]bool) []string {
	var out []string
	for ssid := range gone {
		if found[ssid] {
			out = append(out, ssid)
		}
	}
	sort.Strings(out)
	return out
}
