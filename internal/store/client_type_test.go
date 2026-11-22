package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// phoneByName stands in for internal/clienttype: a name containing "iphone"
// is a phone, anything else unknown.
func phoneByName(_, name string) string {
	if strings.Contains(strings.ToLower(name), "iphone") {
		return "phone"
	}
	return "unknown"
}

func typeFacets(p ClientPage) map[string]int {
	out := map[string]int{}
	for _, f := range p.Type {
		out[f.Value] = f.Count
	}
	return out
}

// A client inserted, or renamed, while a page is being read is either wholly
// in that page's snapshot or wholly absent: never typed by one read and
// filtered by another, which would put a "Likely phone" row under Unknown.
func TestClientsPageTypesComeFromTheSnapshotItPages(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	const named, unnamed, arriving = "aa:00:00:00:05:01", "aa:00:00:00:05:02", "aa:00:00:00:05:03"
	if err := db.UpsertClients(ctx, []SeenClient{
		{MAC: named, Name: "Robins-iPhone", Scope: ScopeLocal},
		{MAC: unnamed, Scope: ScopeLocal},
	}, 9000); err != nil {
		t.Fatal(err)
	}
	var seq int
	var name, path string
	if err := db.SQL().QueryRowContext(ctx, `PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	dsn, err := dsnWithPragmas(path)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	writer.SetMaxOpenConns(1)
	defer writer.Close()

	wrote := false
	typeOf := func(mac, name string) string {
		if !wrote {
			wrote = true
			// Committed by another connection while this page is being read.
			if _, err := writer.ExecContext(ctx, `
INSERT INTO clients(mac, name, first_seen, last_seen, scope) VALUES (?, 'Emmas-iPhone', 9001, 9001, 'local')`, arriving); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.ExecContext(ctx, `UPDATE clients SET name='Kitchen-iPhone' WHERE mac=?`, unnamed); err != nil {
				t.Fatal(err)
			}
		}
		return phoneByName(mac, name)
	}

	unknown, err := db.ClientsPage(ctx, ClientFilter{TypeOf: typeOf, Type: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if !wrote {
		t.Fatal("the interleaved write did not run")
	}
	if unknown.Total != 1 || len(unknown.Clients) != 1 || unknown.Clients[0].MAC != unnamed || unknown.Clients[0].Name != "" {
		t.Fatalf("unknown page mixed snapshots: total %d, rows %+v", unknown.Total, unknown.Clients)
	}
	if f := typeFacets(unknown); f["phone"] != 1 || f["unknown"] != 1 || len(f) != 2 {
		t.Fatalf("type facets mixed snapshots: %v", f)
	}

	// The next read is a new snapshot and sees both writes.
	phones, err := db.ClientsPage(ctx, ClientFilter{TypeOf: phoneByName, Type: "phone"})
	if err != nil {
		t.Fatal(err)
	}
	if phones.Total != 3 {
		t.Fatalf("a new snapshot missed the committed writes: %+v", phones)
	}
}

// SQLite keeps MACs that differ only in case as separate rows. Each has its
// own name and so its own type; neither borrows the other's.
func TestClientsPageTypesCaseOnlyDuplicateMACsSeparately(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	for _, row := range [][2]string{{"AA:00:00:00:06:01", "Robins-iPhone"}, {"aa:00:00:00:06:01", ""}} {
		if _, err := db.SQL().ExecContext(ctx, `
INSERT INTO clients(mac, name, first_seen, last_seen, scope) VALUES (?, ?, 9000, 9000, 'local')`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	for typ, want := range map[string]string{"phone": "AA:00:00:00:06:01", "unknown": "aa:00:00:00:06:01"} {
		p, err := db.ClientsPage(ctx, ClientFilter{TypeOf: phoneByName, Type: typ})
		if err != nil {
			t.Fatal(err)
		}
		if p.Total != 1 || len(p.Clients) != 1 || p.Clients[0].MAC != want {
			t.Errorf("type=%s: total %d rows %+v, want only %s", typ, p.Total, p.Clients, want)
		}
	}
}
