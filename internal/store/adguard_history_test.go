package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
)

func adguardHistoryAudits(t *testing.T, db *DB) []string {
	t.Helper()
	rows, err := db.sql.Query(`SELECT event FROM events WHERE event LIKE 'integration.adguard.history.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatal(err)
		}
		out = append(out, event)
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func adguardHistoryRevision(t *testing.T, db *DB) int64 {
	t.Helper()
	setting, err := db.AdGuardHistorySetting(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return setting.Revision
}

// The schedule is off with no row, needs a saved connection to turn on, and
// each of turning on, turning off and changing the interval leaves its own
// audit row, which names the owner's account but not their address; a
// request that changes nothing leaves none. Removing the connection turns
// the schedule off with its own row.
func TestAdGuardHistoryScheduleIsOffByDefaultAndEveryChangeIsAudited(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if setting, err := db.AdGuardHistorySetting(ctx); err != nil || setting.Enabled || setting.IntervalSeconds != DefaultAdGuardHistoryInterval {
		t.Fatalf("default=%+v err=%v", setting, err)
	}
	if _, _, err := db.SetAdGuardHistory(ctx, actorOf(owner), 0, true, 3600); !errors.Is(err, ErrAdGuardHistoryNotConfigured) {
		t.Fatalf("on without a connection: %v", err)
	}
	if err := db.SaveAdGuardConfig(ctx, integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "reader", Password: "x"}, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		enabled  bool
		interval int64
		changed  bool
		audits   []string
	}{
		{true, 3600, true, []string{AdGuardHistoryEnabledEvent}},
		{true, 3600, false, nil},
		{true, 900, true, []string{AdGuardHistoryIntervalEvent}},
		{false, 21600, true, []string{AdGuardHistoryDisabledEvent, AdGuardHistoryIntervalEvent}},
		{false, 21600, false, nil},
	}
	var want []string
	for i, step := range steps {
		setting, changed, err := db.SetAdGuardHistory(ctx, actorOf(owner), adguardHistoryRevision(t, db), step.enabled, step.interval)
		if err != nil || changed != step.changed || setting.Enabled != step.enabled || setting.IntervalSeconds != step.interval {
			t.Fatalf("step %d: setting=%+v changed=%v err=%v", i, setting, changed, err)
		}
		want = append(want, step.audits...)
		if got := adguardHistoryAudits(t, db); !equalStrings(got, want) {
			t.Fatalf("step %d audits=%v, want %v", i, got, want)
		}
	}
	var withAddress int
	if err := db.sql.QueryRow(`SELECT COUNT(*) FROM events WHERE event LIKE 'integration.adguard.history.%'
AND (detail_json LIKE '%192.0.2.10%' OR json_extract(detail_json,'$.addr') IS NOT NULL)`).Scan(&withAddress); err != nil || withAddress != 0 {
		t.Fatalf("%d history audit row(s) carry the caller's address (err=%v)", withAddress, err)
	}
	if _, _, err := db.SetAdGuardHistory(ctx, actorOf(owner), adguardHistoryRevision(t, db), true, 21600); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteAdGuardConfig(ctx, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	if setting, _ := db.AdGuardHistorySetting(ctx); setting.Enabled {
		t.Fatal("removing the connection left the schedule on")
	}
	want = append(want, AdGuardHistoryEnabledEvent, AdGuardHistoryDisabledEvent)
	if got := adguardHistoryAudits(t, db); !equalStrings(got, want) {
		t.Fatalf("after removal audits=%v, want %v", got, want)
	}
}

// A form opened before another owner's change cannot undo it: an interval
// change against the revision it was opened with, after history was turned
// off, is refused and leaves the schedule off with no audit row. Nor can a
// "turn history on" form opened while the connection was server A turn on
// polling after another owner saved server B, even before the schedule was
// ever changed; and a connection form opened before B was saved cannot
// replace B, or remove it, deleting B's hours.
func TestAdGuardHistoryRefusesAChangeMadeAgainstAnOldRevision(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	first, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.CreateAdmin(ctx, "second", "hash-2", RoleOwner, actorOf(first))
	if err != nil {
		t.Fatal(err)
	}
	serverA := integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "reader", Password: "x"}
	if err := db.SaveAdGuardConfig(ctx, serverA, "owner", 0); err != nil {
		t.Fatal(err)
	}
	openedOnA := adguardHistoryRevision(t, db)
	serverB := serverA
	serverB.URL = "https://other.example.test"
	if err := db.SaveAdGuardConfig(ctx, serverB, "second", openedOnA); err != nil {
		t.Fatal(err)
	}
	before := adguardHistoryAudits(t, db)
	if _, changed, err := db.SetAdGuardHistory(ctx, actorOf(first), openedOnA, true, 3600); !errors.Is(err, ErrAdGuardHistoryChanged) || changed {
		t.Fatalf("stale first enable: changed=%v err=%v", changed, err)
	}
	if setting, _ := db.AdGuardHistorySetting(ctx); setting.Enabled || setting.ChangedAt != nil {
		t.Fatalf("a stale first enable changed the schedule: %+v", setting)
	}
	if got := adguardHistoryAudits(t, db); !equalStrings(got, before) {
		t.Fatalf("a refused first enable was audited: %v", got)
	}

	on, _, err := db.SetAdGuardHistory(ctx, actorOf(first), adguardHistoryRevision(t, db), true, 3600)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := db.RecordAdGuardHistoryPoll(ctx, on.Revision, now, AdGuardHistoryOK,
		[]AdGuardHour{{Hour: now - now%3600 - 3600, Queries: 4, Blocked: 1}}); err != nil {
		t.Fatal(err)
	}
	rotatedA := serverA
	rotatedA.Password = "y"
	if err := db.SaveAdGuardConfig(ctx, rotatedA, "owner", openedOnA); !errors.Is(err, ErrAdGuardConnectionChanged) {
		t.Fatalf("stale connection save: %v", err)
	}
	if err := db.DeleteAdGuardConfig(ctx, "owner", openedOnA); !errors.Is(err, ErrAdGuardConnectionChanged) {
		t.Fatalf("stale connection removal: %v", err)
	}
	if config, err := db.LoadAdGuardConfig(ctx); err != nil || config == nil || config.URL != serverB.URL {
		t.Fatalf("a stale form replaced B: %+v err=%v", config, err)
	}
	if hours, _ := db.AdGuardHistory(ctx, 0, 1<<40); len(hours) != 1 {
		t.Fatalf("a stale form deleted B's hours: %v", hours)
	}

	// Both owners open the form at revision on.Revision; the second turns it off.
	if _, _, err := db.SetAdGuardHistory(ctx, actorOf(second), on.Revision, false, 3600); err != nil {
		t.Fatal(err)
	}
	before = adguardHistoryAudits(t, db)
	if _, changed, err := db.SetAdGuardHistory(ctx, actorOf(first), on.Revision, true, 900); !errors.Is(err, ErrAdGuardHistoryChanged) || changed {
		t.Fatalf("stale interval change: changed=%v err=%v", changed, err)
	}
	if setting, _ := db.AdGuardHistorySetting(ctx); setting.Enabled || setting.IntervalSeconds != 3600 {
		t.Fatalf("a stale form changed the schedule: %+v", setting)
	}
	if got := adguardHistoryAudits(t, db); !equalStrings(got, before) {
		t.Fatalf("a refused change was audited: %v", got)
	}
}

// A stored hour keeps its first reading; a poll that started before the
// connection was replaced, or after the schedule was turned off, stores
// nothing; retention removes hours by age.
func TestAdGuardHistoryPollRecordsAreFirstReadingAndRevisionBound(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	config := integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "reader", Password: "x"}
	if err := db.SaveAdGuardConfig(ctx, config, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	setting, _, err := db.SetAdGuardHistory(ctx, actorOf(owner), adguardHistoryRevision(t, db), true, 3600)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	hour := now - now%3600 - 3600
	if n, err := db.RecordAdGuardHistoryPoll(ctx, setting.Revision, now, AdGuardHistoryOK,
		[]AdGuardHour{{Hour: hour - 3600, Queries: 10, Blocked: 1}, {Hour: hour, Queries: 20, Blocked: 2}}); err != nil || n != 2 {
		t.Fatalf("first poll: n=%d err=%v", n, err)
	}
	// AdGuard Home's statistics were reset: the same hour now reads 0.
	if n, err := db.RecordAdGuardHistoryPoll(ctx, setting.Revision, now+60, AdGuardHistoryOK,
		[]AdGuardHour{{Hour: hour, Queries: 0, Blocked: 0}}); err != nil || n != 0 {
		t.Fatalf("reread: n=%d err=%v", n, err)
	}
	if _, err := db.RecordAdGuardHistoryPoll(ctx, setting.Revision, now+120, AdGuardHistoryUnreachable, nil); err != nil {
		t.Fatal(err)
	}
	got, err := db.AdGuardHistory(ctx, hour-7200, hour+3600)
	if err != nil || len(got) != 2 || got[1] != (AdGuardHour{Hour: hour, Queries: 20, Blocked: 2}) {
		t.Fatalf("stored=%+v err=%v", got, err)
	}
	after, _ := db.AdGuardHistorySetting(ctx)
	if after.LastOutcome != AdGuardHistoryUnreachable || after.LastAttemptAt == nil || *after.LastAttemptAt != now+120 ||
		after.LastSuccessAt == nil || *after.LastSuccessAt != now+60 {
		t.Fatalf("poll outcome=%+v", after)
	}
	// The connection is saved again (same server) while a poll is in flight.
	if err := db.SaveAdGuardConfig(ctx, config, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordAdGuardHistoryPoll(ctx, setting.Revision, now+180, AdGuardHistoryOK,
		[]AdGuardHour{{Hour: hour - 7200, Queries: 5, Blocked: 0}}); !errors.Is(err, ErrAdGuardHistoryStale) {
		t.Fatalf("stale poll: %v", err)
	}
	current, _ := db.AdGuardHistorySetting(ctx)
	if _, _, err := db.SetAdGuardHistory(ctx, actorOf(owner), current.Revision, false, 3600); err != nil {
		t.Fatal(err)
	}
	off, _ := db.AdGuardHistorySetting(ctx)
	if _, err := db.RecordAdGuardHistoryPoll(ctx, off.Revision, now+240, AdGuardHistoryUnreachable, nil); !errors.Is(err, ErrAdGuardHistoryStale) {
		t.Fatalf("poll while off: %v", err)
	}
	if off.LastAttemptAt == nil || *off.LastAttemptAt != *current.LastAttemptAt {
		t.Fatal("a refused poll changed the outcome")
	}
	res, err := db.Prune(ctx, time.Unix(hour+DefaultAdGuardHistoryRetention.Milliseconds()/1000, 0), Retention{AdGuardHistory: DefaultAdGuardHistoryRetention})
	if err != nil || res.AdGuardHistory != 1 {
		t.Fatalf("prune=%+v err=%v", res, err)
	}
	if got, _ := db.AdGuardHistory(ctx, 0, hour+3600); len(got) != 1 || got[0].Hour != hour {
		t.Fatalf("after prune=%+v", got)
	}
}

// A fast server clock cannot reserve hours ahead of time: a batch with an
// hour not yet completed by the controller's clock (plus the allowed skew)
// is refused whole, so the correct reading of those hours is stored once
// the clocks agree. The table never holds more than retention's hours: a
// poll removes what aged out in the same transaction.
func TestAdGuardHistoryRefusesUncompletedHoursAndStaysBounded(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAdGuardConfig(ctx, integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "reader", Password: "x"}, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	setting, _, err := db.SetAdGuardHistory(ctx, actorOf(owner), adguardHistoryRevision(t, db), true, 3600)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	current := now - now%3600
	// The next hour on the controller's clock, read from a server well ahead.
	if _, err := db.RecordAdGuardHistoryPoll(ctx, setting.Revision, now, AdGuardHistoryOK,
		[]AdGuardHour{{Hour: current - 3600, Queries: 1, Blocked: 0}, {Hour: current + 3600, Queries: 99, Blocked: 9}}); err == nil {
		t.Fatal("an uncompleted hour was accepted")
	}
	if got, _ := db.AdGuardHistory(ctx, 0, 1<<40); len(got) != 0 {
		t.Fatalf("a refused batch stored %+v", got)
	}
	// The clocks agree again: the same hours read correctly are stored.
	if n, err := db.RecordAdGuardHistoryPoll(ctx, setting.Revision, current+2*3600+120, AdGuardHistoryOK,
		[]AdGuardHour{{Hour: current - 3600, Queries: 1, Blocked: 0}, {Hour: current + 3600, Queries: 42, Blocked: 4}}); err != nil || n != 2 {
		t.Fatalf("corrected poll: n=%d err=%v", n, err)
	}
	// Fill the whole retention, then poll a day later: the day that aged out
	// goes in the same transaction and the count stays at the bound.
	base := current - (MaxAdGuardHistoryRows-1)*3600
	if _, err := db.sql.ExecContext(ctx, `WITH RECURSIVE h(x) AS (SELECT ? UNION ALL SELECT x+3600 FROM h WHERE x+3600<?)
INSERT OR IGNORE INTO adguard_history SELECT x,1,0,? FROM h`, base, current-3600, now); err != nil {
		t.Fatal(err)
	}
	later := current + 26*3600 + 120
	day := make([]AdGuardHour, 0, 24)
	for h := current + 2*3600; h < current+26*3600; h += 3600 {
		day = append(day, AdGuardHour{Hour: h, Queries: 2, Blocked: 1})
	}
	if _, err := db.RecordAdGuardHistoryPoll(ctx, setting.Revision, later, AdGuardHistoryOK, day); err != nil {
		t.Fatal(err)
	}
	var rows, oldest int64
	if err := db.sql.QueryRow(`SELECT COUNT(*),MIN(hour) FROM adguard_history`).Scan(&rows, &oldest); err != nil {
		t.Fatal(err)
	}
	if rows > MaxAdGuardHistoryRows || oldest < later-int64(DefaultAdGuardHistoryRetention/time.Second) {
		t.Fatalf("rows=%d oldest=%d, want at most %d rows from %d", rows, oldest, MaxAdGuardHistoryRows, later-int64(DefaultAdGuardHistoryRetention/time.Second))
	}
}

// Stored hours belong to the server they were read from: saving new
// credentials for the same server, under any spelling of its origin, keeps
// them; moving the connection to another server, or removing it, deletes
// them, and the audit row says how many.
func TestAdGuardHistoryIsClearedWhenTheServerChanges(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	owner, err := db.CreateFirstAdmin(ctx, "owner", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	first := integrations.AdGuardConfig{URL: "https://dns.example.test", Username: "reader", Password: "x"}
	if err := db.SaveAdGuardConfig(ctx, first, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	setting, _, err := db.SetAdGuardHistory(ctx, actorOf(owner), adguardHistoryRevision(t, db), true, 3600)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	hour := now - now%3600 - 3600
	seed := func(revision int64) {
		t.Helper()
		if _, err := db.RecordAdGuardHistoryPoll(ctx, revision, now, AdGuardHistoryOK,
			[]AdGuardHour{{Hour: hour - 3600, Queries: 3, Blocked: 1}, {Hour: hour, Queries: 4, Blocked: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	stored := func() int {
		got, err := db.AdGuardHistory(ctx, 0, 1<<40)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	lastCleared := func() string {
		var cleared *string
		if err := db.sql.QueryRow(`SELECT json_extract(detail_json,'$.history_hours_cleared') FROM events
WHERE event LIKE 'integration.adguard.%' AND event NOT LIKE 'integration.adguard.history.%' ORDER BY id DESC LIMIT 1`).Scan(&cleared); err != nil {
			t.Fatal(err)
		}
		if cleared == nil {
			return ""
		}
		return *cleared
	}
	seed(setting.Revision)
	rotated := first
	rotated.Password = "y"
	rotated.URL = "https://DNS.example.test:443/"
	if err := db.SaveAdGuardConfig(ctx, rotated, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	lastPoll := func() (bool, string) {
		t.Helper()
		got, err := db.AdGuardHistorySetting(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return got.LastAttemptAt != nil || got.LastSuccessAt != nil, got.LastOutcome
	}
	if attempted, outcome := lastPoll(); stored() != 2 || lastCleared() != "" || !attempted || outcome != AdGuardHistoryOK {
		t.Fatalf("new credentials for the same server: %d hours, cleared %q, poll status kept %v %q", stored(), lastCleared(), attempted, outcome)
	}
	moved := rotated
	moved.URL = "https://other.example.test"
	if err := db.SaveAdGuardConfig(ctx, moved, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	// The old server's last poll is not shown as the new one's.
	if attempted, outcome := lastPoll(); stored() != 0 || lastCleared() != "2" || attempted || outcome != "" {
		t.Fatalf("another server: %d hours, cleared %q, poll status %v %q", stored(), lastCleared(), attempted, outcome)
	}
	seed(adguardHistoryRevision(t, db))
	if err := db.DeleteAdGuardConfig(ctx, "owner", adguardHistoryRevision(t, db)); err != nil {
		t.Fatal(err)
	}
	if stored() != 0 || lastCleared() != "2" {
		t.Fatalf("removed: %d hours, cleared %q", stored(), lastCleared())
	}
}
