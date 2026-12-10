package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
)

// A v29 database keeps its speed tests, which ran under no recorded plan, and
// gains the plan table empty. Its tests are numbered in their created_at order,
// ties broken by id, and keep their recorded finish as the measured one. A
// plan table whose bounds were loosened is refused at open rather than trusted.
func TestSchema30AddsTheContractedPlan(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v29.db")
	keeper := testProtector(t, path)
	db, err := Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatal(err)
	}
	// Created in this order, but numbered by created_at: b and c tie at 5.
	for _, step := range []struct {
		id       string
		created  int64
		finished int64
	}{{"c", 5, 7}, {"a", 9, 12}, {"b", 5, 6}} {
		if _, err := db.CreateSpeedTest(ctx, speedJob(step.id, step.created), speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
		if err := db.FinishSpeedTest(ctx, step.id, "completed", speedtest.Measurement{}, "", step.finished, speedtest.MaxHistory); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
DROP TABLE speed_test_attempts;
DROP TABLE speed_test_contracts;
DROP TABLE internet_plan;
UPDATE schema_version SET version=29 WHERE version=(SELECT MAX(version) FROM schema_version);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = Open(ctx, driver, path, keeper)
	if err != nil {
		t.Fatalf("migrate v29: %v", err)
	}
	jobs, err := db.SpeedTests(ctx, 10)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("migrated tests=%+v err=%v", jobs, err)
	}
	for i, want := range []struct {
		id       string
		seq      int64
		finished int64
	}{{"a", 3, 12}, {"c", 2, 7}, {"b", 1, 6}} {
		job := jobs[i]
		if job.ID != want.id || job.Sequence != want.seq || job.MeasuredFinishedAt == nil ||
			*job.MeasuredFinishedAt != want.finished || job.ContractedDownloadMbps != nil || job.ContractedUploadMbps != nil {
			t.Fatalf("migrated test %d=%+v, want %+v", i, job, want)
		}
	}
	// The attempt rows cascade with their tests: pruning to one terminal test
	// leaves it, the new active test and their two rows.
	if _, err := db.CreateSpeedTest(ctx, speedJob("d", 30), 1); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.SQL().QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM speed_test_attempts)+(SELECT COUNT(*) FROM speed_tests)`).Scan(&rows); err != nil || rows != 4 {
		t.Fatalf("rows after prune to one terminal test=%d err=%v, want the active test and the newest terminal one", rows, err)
	}
	if plan, err := db.InternetPlan(ctx); err != nil || plan.UpdatedAt != 0 {
		t.Fatalf("migrated plan=%+v err=%v", plan, err)
	}
	if _, err := db.SQL().ExecContext(ctx, `BEGIN;
DROP TABLE internet_plan;
CREATE TABLE internet_plan (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  download_mbps REAL,
  upload_mbps REAL CHECK (upload_mbps IS NULL OR (upload_mbps > 0 AND upload_mbps <= 100000)),
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL
);
COMMIT`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if reopened, err := Open(ctx, driver, path, keeper); err == nil || !strings.Contains(err.Error(), "schema v30 attestation") {
		if reopened != nil {
			reopened.Close()
		}
		t.Fatalf("loosened plan table accepted: %v", err)
	}
}

// The attempt order must cover every test exactly once: a database whose
// newest test lost its attempt row, so an older result would read as the
// latest, is refused at open, as is a terminal test with no measured finish.
func TestSchema30RefusesAnIncompleteAttemptOrder(t *testing.T) {
	for name, damage := range map[string]string{
		"missing row":    `DELETE FROM speed_test_attempts WHERE job_id='newest'`,
		"missing finish": `UPDATE speed_test_attempts SET measured_finished_at=NULL WHERE job_id='newest'`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "damaged.db")
			keeper := testProtector(t, path)
			db, err := Open(ctx, driver, path, keeper)
			if err != nil {
				t.Fatal(err)
			}
			for i, id := range []string{"older", "newest"} {
				if _, err := db.CreateSpeedTest(ctx, speedJob(id, int64(i+1)), speedtest.MaxHistory); err != nil {
					t.Fatal(err)
				}
				if err := db.FinishSpeedTest(ctx, id, "completed", speedtest.Measurement{}, "", int64(i+2), speedtest.MaxHistory); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.SQL().ExecContext(ctx, damage); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if reopened, err := Open(ctx, driver, path, keeper); err == nil || !strings.Contains(err.Error(), "schema v30 attestation") {
				if reopened != nil {
					reopened.Close()
				}
				t.Fatalf("damaged attempt order accepted: %v", err)
			}
		})
	}
}
