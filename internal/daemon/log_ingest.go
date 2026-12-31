package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/observability"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

const (
	openWRTLogSource       = "openwrt-logd"
	emptyLogCursorPosition = "empty"
)

type logIngestStore interface {
	LoadIngestCursor(context.Context, int64, string) (store.IngestCursor, error)
	AppendLogPage(context.Context, store.LogPage) (int, error)
	AssociationSeed(context.Context) ([]store.AssociationEvent, error)
}

// logIngestor serialises pages because roaming is correlated across devices.
// Its cursor and correlator only advance after the matching SQLite transaction.
type logIngestor struct {
	mu           sync.Mutex
	store        logIngestStore
	cursors      map[int64]observability.LogCursor
	empty        map[int64]bool
	gaps         map[int64]int64
	loaded       map[int64]bool
	restored     bool
	associations *observability.AssociationCorrelator
}

func newLogIngestor(db logIngestStore) *logIngestor {
	return &logIngestor{
		store:        db,
		cursors:      map[int64]observability.LogCursor{},
		empty:        map[int64]bool{},
		gaps:         map[int64]int64{},
		loaded:       map[int64]bool{},
		associations: observability.NewAssociationCorrelator(),
	}
}

// forgetDevice drops every process-local producer position and association
// inference that could name a reusable device ID. The correlator is rebuilt
// from durable events on the next page; cursor and event persistence advance
// together, so that rebuild loses no committed state and also clears pending
// FT markers that do not themselves carry a device ID.
func (l *logIngestor) forgetDevice(deviceID int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.cursors, deviceID)
	delete(l.empty, deviceID)
	delete(l.gaps, deviceID)
	delete(l.loaded, deviceID)
	l.associations = observability.NewAssociationCorrelator()
	l.restored = false
}

func (l *logIngestor) record(ctx context.Context, deviceID int64, ingestedAt time.Time,
	epoch observability.LogEpoch, rows []observability.LogEntry) error {
	if deviceID <= 0 || epoch.BootID == "" || epoch.PID <= 0 {
		return errors.New("log ingest: device and producer epoch are required")
	}
	// Like undecodable log.read rows, an unusable timestamp rejects the page.
	// Keeping the cursor unchanged leaves any lost interval unproven.
	latest := uint64(ingestedAt.Add(24 * time.Hour).UnixMilli())
	for i, row := range rows {
		if row.TimeMS > latest {
			return fmt.Errorf("log ingest: row %d timestamp is more than one day ahead of the controller", i)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.restore(ctx); err != nil {
		return err
	}

	cursor, err := l.cursor(ctx, deviceID)
	if err != nil {
		return err
	}
	advance := observability.AdvanceLogCursor(cursor, epoch, rows)
	if l.empty[deviceID] && len(advance.Entries) > 0 {
		advance.Gap = true
		advance.Reason = "continuity after an observed-empty log page cannot be proven"
	}
	gapAt := l.gaps[deviceID]
	if len(rows) == 0 {
		// A successful full-ring read becoming empty means the producer ring was
		// cleared. Even with the same boot/PID, rows may have existed and vanished
		// between polls. Start a new local generation so reused u32 IDs cannot
		// collide with durable events from before the clear.
		nextCursor := observability.LogCursor{Epoch: epoch, Generation: cursor.Generation}
		discontinuous := cursor.Valid || (l.empty[deviceID] && cursor.Epoch != epoch)
		if discontinuous {
			nextCursor.Generation++
			gapAt = ingestedAt.UnixMilli()
		}
		next := store.IngestCursor{
			DeviceID: deviceID, Source: openWRTLogSource,
			BootID: nextCursor.SourceBoot(), Cursor: emptyLogCursorPosition,
			UpdatedAt: ingestedAt.UnixMilli(), ContinuityGapAt: gapAt,
		}
		// An empty ring proves nothing about the time since the last read, so
		// it extends no log coverage; a router first read empty still joins
		// the routers whose silence a disconnect needs.
		if _, err := l.store.AppendLogPage(ctx, store.LogPage{Cursor: next, Coverage: store.CoverageJoin}); err != nil {
			return fmt.Errorf("log ingest: persist empty observation: %w", err)
		}
		if discontinuous {
			// Any missing AP log interval can hide a cross-device roam. Keeping
			// another AP's prior association would make the next row look like a
			// proven roam from stale fleet state.
			l.associations = observability.NewAssociationCorrelator()
		}
		nextCursor.Valid = false
		l.cursors[deviceID] = nextCursor
		l.empty[deviceID] = true
		l.gaps[deviceID] = gapAt
		l.loaded[deviceID] = true
		return nil
	}
	if !advance.Cursor.Valid || (len(advance.Entries) == 0 && advance.Cursor == cursor) {
		next := store.IngestCursor{
			DeviceID: deviceID, Source: openWRTLogSource,
			BootID: cursor.SourceBoot(), Cursor: cursor.Position(),
			UpdatedAt: ingestedAt.UnixMilli(), ContinuityGapAt: gapAt,
		}
		// The same newest row again proves the log ran on without a gap.
		coverage := store.CoverageNone
		if cursor.Valid && advance.Cursor.Valid {
			coverage = store.CoverageExtend
		}
		if _, err := l.store.AppendLogPage(ctx, store.LogPage{Cursor: next, Coverage: coverage}); err != nil {
			return fmt.Errorf("log ingest: persist observed overlap: %w", err)
		}
		l.loaded[deviceID] = true
		return nil
	}
	breaks := advance.Gap || advance.Reset || advance.ClockRegressed
	if breaks {
		gapAt = ingestedAt.UnixMilli()
	}

	// Correlation starts over where ordering stops being trustworthy: at the
	// page's first row after a ring gap, a producer restart or a step back
	// from the last row read, and at every row where the router's clock
	// steps back within the page. Rows before the last step inside the page
	// are kept out of the coverage span the page starts: nothing places them
	// in it.
	entries := advance.Entries
	stepsBack := func(i int) bool { return i > 0 && entries[i].TimeMS < entries[i-1].TimeMS }
	lastStep := 0
	for i := range entries {
		if stepsBack(i) {
			lastStep = i
		}
	}
	pageBreak := advance.Gap || advance.Reset || (cursor.Valid && len(entries) > 0 && entries[0].TimeMS < cursor.LastTimeMS)
	correlator := l.associations.Clone()
	events := make([]store.Event, 0, len(entries))
	var associations []store.AssociationRecord
	station := false
	// The time range, in event seconds, of the page's lines that complete a
	// fast transition or that one may explain.
	var fastRoamFrom, fastRoamThrough int64
	// The last late line kept per client on this page: hostapd logs each
	// association and departure twice, and a late repeat adds nothing.
	lastLate := map[string]store.AssociationRecord{}
	for i, row := range entries {
		reset := (pageBreak && i == 0) || stepsBack(i)
		if reset {
			correlator = observability.NewAssociationCorrelator()
		}
		event, association := logStoreEvent(deviceID, ingestedAt.UnixMilli(), advance.Cursor.SourceBoot(), row, correlator)
		station = station || event.Category == "client"
		if event.TS > 0 && fastRoamLine(row.Message) {
			if fastRoamFrom == 0 || event.TS < fastRoamFrom {
				fastRoamFrom = event.TS
			}
			fastRoamThrough = max(fastRoamThrough, event.TS)
		}
		if reset {
			detail, _ := event.Detail.(map[string]any)
			detail["ingest_gap"] = advance.Gap
			detail["producer_reset"] = advance.Reset
			detail["producer_clock_regressed"] = advance.ClockRegressed
			detail["association_correlation_reset"] = true
			detail["continuity_reason"] = advance.Reason
			event.Detail = detail
		}
		if association != nil {
			mac := association.ClientMAC
			if previous, ok := lastLate[mac]; ok && association.Late && previous.Action == association.Action &&
				previous.Iface == association.Iface {
				association = nil
			} else if association.Late {
				lastLate[mac] = *association
			} else {
				delete(lastLate, mac)
			}
		}
		if association != nil {
			association.Event = len(events)
			association.Uncovered = i < lastStep
			associations = append(associations, *association)
		}
		events = append(events, event)
	}
	// A page whose correlation had to start over begins a new coverage span:
	// whatever happened between the last span and this page is a gap.
	coverage := store.CoverageExtend
	if breaks {
		coverage = store.CoverageRestart
	}

	next := store.IngestCursor{
		DeviceID:        deviceID,
		Source:          openWRTLogSource,
		BootID:          advance.Cursor.SourceBoot(),
		Cursor:          advance.Cursor.Position(),
		UpdatedAt:       ingestedAt.UnixMilli(),
		ContinuityGapAt: gapAt,
	}
	if _, err := l.store.AppendLogPage(ctx, store.LogPage{
		Events: events, Associations: associations, Cursor: next, Coverage: coverage, Wireless: station,
		FastRoamFrom: fastRoamFrom, FastRoamThrough: fastRoamThrough,
	}); err != nil {
		return fmt.Errorf("log ingest: persist page: %w", err)
	}
	l.cursors[deviceID] = advance.Cursor
	delete(l.empty, deviceID)
	l.gaps[deviceID] = gapAt
	l.loaded[deviceID] = true
	l.associations = correlator
	return nil
}

// restore rebuilds the correlator, once per process, by replaying each
// client's newest retained transitions in the order they were stored: it ends
// where the live correlator ended, a reconciled make-before-break roam and a
// departure's attachment start included, so a join elsewhere within the roam
// window after a restart is still the roam it ended.
func (l *logIngestor) restore(ctx context.Context) error {
	if l.restored {
		return nil
	}
	rows, err := l.store.AssociationSeed(ctx)
	if err != nil {
		return fmt.Errorf("log ingest: restore associations: %w", err)
	}
	seed := observability.NewAssociationCorrelator()
	for _, row := range rows {
		action := observability.WirelessConnect
		if row.Action == string(observability.WirelessDisconnect) {
			action = observability.WirelessDisconnect
		}
		seed.Observe(row.DeviceID, uint64(row.AtMS), observability.WirelessLog{
			Action: action, MAC: row.ClientMAC, Iface: row.Iface, FastTransition: row.FastTransition,
		})
	}
	seed.MarkRestored()
	l.associations = seed
	l.restored = true
	return nil
}

func (l *logIngestor) cursor(ctx context.Context, deviceID int64) (observability.LogCursor, error) {
	if l.loaded[deviceID] {
		return l.cursors[deviceID], nil
	}
	stored, err := l.store.LoadIngestCursor(ctx, deviceID, openWRTLogSource)
	if errors.Is(err, store.ErrNotFound) {
		l.loaded[deviceID] = true
		return observability.LogCursor{}, nil
	}
	if err != nil {
		return observability.LogCursor{}, fmt.Errorf("log ingest: load cursor: %w", err)
	}
	if stored.Cursor == emptyLogCursorPosition {
		cursor, err := observability.ParseLogCursor(stored.BootID, "0:1")
		if err != nil {
			return observability.LogCursor{}, fmt.Errorf("log ingest: stored empty cursor: %w", err)
		}
		cursor.LastID, cursor.LastTimeMS, cursor.Valid = 0, 0, false
		l.cursors[deviceID] = cursor
		l.empty[deviceID] = true
		l.gaps[deviceID] = stored.ContinuityGapAt
		l.loaded[deviceID] = true
		return cursor, nil
	}
	cursor, err := observability.ParseLogCursor(stored.BootID, stored.Cursor)
	if err != nil {
		return observability.LogCursor{}, fmt.Errorf("log ingest: stored cursor: %w", err)
	}
	l.cursors[deviceID] = cursor
	l.gaps[deviceID] = stored.ContinuityGapAt
	l.loaded[deviceID] = true
	return cursor, nil
}

// logStoreEvent is the router-log event for row and, when the row is a
// connect, disconnect or roam the correlator accepted, the association
// transition to keep beside it for 30 days. A connect or disconnect from
// another access point stamped before the client's current evidence is kept
// too, as it was logged (Late): the correlator cannot redo the transitions
// it already made, but a report reads both routers' lines in time order.
// A hostapd station line makes the event's category "client".
func logStoreEvent(deviceID, ingestedAt int64, sourceBoot string,
	row observability.LogEntry, correlator *observability.AssociationCorrelator) (store.Event, *store.AssociationRecord) {
	message := observability.SanitizeLogMessage(row.Message)
	detail := map[string]any{
		"message":        message,
		"facility":       row.Facility(),
		"priority":       row.Priority,
		"source_time_ms": row.TimeMS,
	}
	event := store.Event{
		TS:         int64(row.TimeMS / 1000),
		DeviceID:   &deviceID,
		Category:   "system",
		Severity:   logSeverity(row.Severity()),
		Event:      "openwrt.log",
		Detail:     detail,
		Source:     openWRTLogSource,
		SourceID:   row.SourceID(),
		SourceBoot: sourceBoot,
		IngestedAt: ingestedAt,
	}
	if store.IsOpenWRTIPv6RANoDefaultRouteLog(row.Priority, message) {
		event.Event = store.EventOpenWRTIPv6RANoDefaultRoute
		event.SourceID = store.EventOpenWRTIPv6RANoDefaultRouteSourceID
		detail["condition"] = "ipv6_ra_no_default_route"
		detail["occurrences"] = 1
		detail["first_source_time_ms"] = row.TimeMS
		detail["last_source_time_ms"] = row.TimeMS
		detail["first_source_id"] = row.SourceID()
		detail["last_source_id"] = row.SourceID()
		detail["address_family"] = "ipv6"
		detail["router_advertisement_lifetime"] = 0
		return event, nil
	}
	if iface, ok := observability.ParseKeyAdditionFailure(message); ok && event.Severity == "error" {
		// An error until a completed fast transition explains it, on this
		// page or a later one (store.LogPage.FastRoamFrom).
		event.InIface = iface
		detail["condition"] = store.ConditionKeyAddFailed
		return event, nil
	}
	if observability.MissingFTKey(message) && event.Severity == "warning" {
		detail["condition"] = store.ConditionFTKeyMissing
		return event, nil
	}
	wireless, ok := observability.ParseWirelessLog(row.Message)
	if !ok {
		return event, nil
	}
	event.Category = "client"
	event.ClientMAC = wireless.MAC
	event.InIface = wireless.Iface
	if wireless.Action == observability.WirelessConnect {
		// What the line itself says, whatever the correlator makes of it: a
		// line read out of order or repeating an attachment is still a join.
		detail[store.DetailStationJoined] = true
		if wireless.FastTransition {
			detail[store.DetailFastJoin] = true
		}
	}
	event.Action = string(wireless.Action)
	event.Event = "client." + string(wireless.Action)
	transition, emitted := correlator.Observe(deviceID, row.TimeMS, wireless)
	if !emitted {
		if transition.IgnoredReason != "" {
			event.Action = ""
			event.Event = "openwrt.log"
			detail["association_correlation"] = "ignored"
			detail["association_correlation_reason"] = transition.IgnoredReason
		}
		if transition.Late {
			detail["association_correlation"] = "late"
			return event, &store.AssociationRecord{AtMS: int64(row.TimeMS), ClientMAC: wireless.MAC,
				Action: string(transition.Action), DeviceID: deviceID, Iface: wireless.Iface, Late: true}
		}
		return event, nil
	}
	event.Action = string(transition.Action)
	event.Event = "client." + string(transition.Action)
	association := &store.AssociationRecord{
		AtMS: int64(row.TimeMS), ClientMAC: wireless.MAC, Action: string(transition.Action),
		DeviceID: deviceID, Iface: wireless.Iface,
	}
	if transition.From != nil {
		detail["from_device_id"] = transition.From.DeviceID
		detail["from_iface"] = transition.From.Iface
		if transition.Action == observability.WirelessRoam {
			association.FromDeviceID, association.FromIface = transition.From.DeviceID, transition.From.Iface
		}
	}
	if transition.To != nil {
		detail["to_device_id"] = transition.To.DeviceID
		detail["to_iface"] = transition.To.Iface
		detail["fast_transition"] = transition.To.FastTransition
		association.FastTransition = transition.To.FastTransition
	}
	if transition.Repeat {
		// The 24-hour log keeps the line; the 30-day history keeps only
		// changes, so hostapd's paired lines do not double the row count. A
		// repeat that first says the attachment was a fast transition amends
		// the row that recorded it.
		if transition.AmendFast && transition.To != nil {
			return event, &store.AssociationRecord{AtMS: int64(transition.To.SinceMS), ClientMAC: wireless.MAC,
				Action: string(observability.WirelessConnect), DeviceID: deviceID, Iface: wireless.Iface, AmendFast: true}
		}
		return event, nil
	}
	return event, association
}

// fastRoamLine reports whether message completes a fast transition or is one
// of the lines a completed one may explain.
func fastRoamLine(message string) bool {
	if _, ok := observability.ParseKeyAdditionFailure(message); ok || observability.MissingFTKey(message) {
		return true
	}
	wireless, ok := observability.ParseWirelessLog(message)
	return ok && wireless.FastTransition
}

func logSeverity(priority uint32) string {
	switch {
	case priority <= 3:
		return "error"
	case priority == 4:
		return "warning"
	default:
		return "info"
	}
}
