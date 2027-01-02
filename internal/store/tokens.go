package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// apiTokenSchemaSQL is migration 27: credentials for scripts and integrations
// that are not a browser session.
//
// Only a SHA-256 digest of the secret is kept. The secret is 256 random bits,
// so a fast digest is enough: there is nothing to brute-force, and a slow hash
// would turn every scripted request into password work. The role column is a
// ceiling, never a grant: a request runs at the lower of it and the owning
// account's current role. 'owner' is not an allowed ceiling, so no token can
// reach account, backup or restore administration. AUTOINCREMENT keeps a
// revoked token's id from being reused, so an id in an audit row names one
// token forever.
const apiTokenSchemaSQL = `CREATE TABLE IF NOT EXISTS api_tokens (
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 admin_id INTEGER NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
 name TEXT NOT NULL CHECK (length(name)>=1 AND length(name)<=64),
 secret_hash BLOB NOT NULL CHECK (length(secret_hash)=32),
 role TEXT NOT NULL DEFAULT 'viewer' CHECK (role IN ('viewer','operator','admin')),
 created_at INTEGER NOT NULL,
 expires_at INTEGER NOT NULL CHECK (expires_at>created_at),
 last_used_at INTEGER
)`

var apiTokenMigration = []string{
	apiTokenSchemaSQL,
	`CREATE UNIQUE INDEX IF NOT EXISTS api_tokens_secret_hash ON api_tokens(secret_hash)`,
	`CREATE INDEX IF NOT EXISTS api_tokens_admin ON api_tokens(admin_id)`,
}

// Limits on API tokens. MaxAPITokenLifetime bounds a forgotten token; there is
// no "never expires". MaxAPITokens is also the recovery bound on the table, so
// a database the API can produce always passes backup and restore validation.
const (
	MaxAPITokensPerAccount = 25
	MaxAPITokens           = 4096
	MaxAPITokenLifetime    = 365 * 24 * time.Hour
	MaxAPITokenNameLength  = 64
)

var (
	// ErrAPITokenInvalid covers an unknown, revoked or expired token, or one
	// whose account can no longer sign in. Callers must not tell them apart to
	// the presenter.
	ErrAPITokenInvalid = errors.New("store: API token is unknown, revoked or expired")
	// ErrAPITokenLimit refuses a token beyond MaxAPITokensPerAccount.
	ErrAPITokenLimit = errors.New("store: this account already has the maximum number of API tokens")
	// ErrAPITokenControllerLimit refuses a token beyond MaxAPITokens.
	ErrAPITokenControllerLimit = errors.New("store: the controller already has the maximum number of API tokens")
	// ErrAPITokenCredentialChanged refuses creation when the actor's password
	// changed after the confirmation the request relies on.
	ErrAPITokenCredentialChanged = errors.New("store: the account password changed since it was confirmed")
	// ErrInvalidAPIToken rejects a malformed name, ceiling, expiry or digest.
	ErrInvalidAPIToken = errors.New("store: invalid API token request")
)

// APIToken is one stored token. It never carries the secret or its digest.
// Assistant marks a token made for assistant access (mcp_tokens): it is read
// only, accepted on /mcp, and refused on the REST API.
type APIToken struct {
	ID            int64
	AdminID       int64
	OwnerUsername string
	Name          string
	Role          AccountRole
	CreatedAt     int64
	ExpiresAt     int64
	LastUsedAt    *int64
	Assistant     bool
}

// APITokenPrincipal is what a presented token authenticates as: the token and
// the account that owns it, as both stand at the moment of the lookup.
type APITokenPrincipal struct {
	Token       APIToken
	AccountRole AccountRole
}

// ValidAPITokenCeiling reports whether role may be a token's ceiling.
func ValidAPITokenCeiling(role AccountRole) bool {
	switch role {
	case RoleViewer, RoleOperator, RoleAdmin:
		return true
	default:
		return false
	}
}

// NormalizeAPITokenName trims a token label and reports whether it is
// acceptable: 1-64 characters, no control characters.
func NormalizeAPITokenName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > MaxAPITokenNameLength {
		return "", false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return name, true
}

const apiTokenColumns = `t.id,t.admin_id,a.username,t.name,t.role,t.created_at,t.expires_at,t.last_used_at,
 m.token_id IS NOT NULL`

// apiTokenFrom joins a token to its owner and to its assistant marking.
const apiTokenFrom = `FROM api_tokens t JOIN admins a ON a.id=t.admin_id LEFT JOIN mcp_tokens m ON m.token_id=t.id`

func scanAPIToken(row scanner) (*APIToken, error) {
	var token APIToken
	err := row.Scan(&token.ID, &token.AdminID, &token.OwnerUsername, &token.Name, &token.Role,
		&token.CreatedAt, &token.ExpiresAt, &token.LastUsedAt, &token.Assistant)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: scan API token: %w", err)
	}
	if !ValidAPITokenCeiling(token.Role) {
		return nil, errors.New("store: API token row has an invalid role ceiling")
	}
	return &token, nil
}

// CreateAPIToken stores a token for the acting owner and its audit row in one
// transaction. The actor must be an enabled owner when the write commits, not
// merely when the request began, and credential must still be the actor's
// password hash: a password reset that commits first ends the confirmation the
// request was admitted on, even before its sessions are dropped. An assistant
// token is marked in mcp_tokens in the same transaction and must have the
// viewer ceiling.
func (db *DB) CreateAPIToken(ctx context.Context, actor AccountActor, credential string, name string,
	role AccountRole, assistant bool, secretHash []byte, expiresAt time.Time) (*APIToken, error) {
	name, ok := NormalizeAPITokenName(name)
	if !ok || !ValidAPITokenCeiling(role) || len(secretHash) != 32 || (assistant && role != RoleViewer) {
		return nil, ErrInvalidAPIToken
	}
	if err := validateAccountActor(actor); err != nil {
		return nil, err
	}
	now := time.Now()
	if !expiresAt.After(now) || expiresAt.Sub(now) > MaxAPITokenLifetime+time.Minute {
		return nil, ErrInvalidAPIToken
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: begin API token creation: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT pass_hash FROM admins WHERE id=?`,
		actor.AdminID).Scan(&current); err != nil {
		return nil, fmt.Errorf("store: read API token actor credential: %w", err)
	}
	if credential == "" || subtle.ConstantTimeCompare([]byte(current), []byte(credential)) != 1 {
		return nil, ErrAPITokenCredentialChanged
	}
	var count, total int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(admin_id=?),0), COUNT(*) FROM api_tokens`,
		actor.AdminID).Scan(&count, &total); err != nil {
		return nil, fmt.Errorf("store: count API tokens: %w", err)
	}
	if count >= MaxAPITokensPerAccount {
		return nil, ErrAPITokenLimit
	}
	if total >= MaxAPITokens {
		return nil, ErrAPITokenControllerLimit
	}
	res, err := execRows(ctx, tx, 1, "create API token", `INSERT INTO api_tokens
(admin_id,name,secret_hash,role,created_at,expires_at) VALUES (?,?,?,?,?,?)`,
		actor.AdminID, name, secretHash, role, now.Unix(), expiresAt.Unix())
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("store: read new API token id: %w", err)
	}
	if assistant {
		// A marker that was not written would leave a script token.
		if _, err := execRows(ctx, tx, 1, "mark assistant token",
			`INSERT INTO mcp_tokens (token_id) VALUES (?)`, id); err != nil {
			return nil, err
		}
	}
	owner, err := adminByIDOn(ctx, tx, actor.AdminID)
	if err != nil {
		return nil, err
	}
	token := &APIToken{ID: id, AdminID: owner.ID, OwnerUsername: owner.Username, Name: name,
		Role: role, CreatedAt: now.Unix(), ExpiresAt: expiresAt.Unix(), Assistant: assistant}
	if err := appendAccountAudit(ctx, tx, "auth.api_token_created", actor, owner, map[string]any{
		"token_id": id, "token_name": name, "role": role, "expires_at": token.ExpiresAt, "assistant": assistant,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("store: commit API token creation: %w", err)
	}
	return token, nil
}

// APITokens lists every token on the controller, newest first.
func (db *DB) APITokens(ctx context.Context) ([]*APIToken, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT `+apiTokenColumns+`
`+apiTokenFrom+`
WHERE a.deleted_at IS NULL ORDER BY t.created_at DESC, t.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list API tokens: %w", err)
	}
	defer rows.Close()
	tokens := []*APIToken{}
	for rows.Next() {
		token, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

// RevokeAPIToken deletes one token and writes its audit row in the same
// transaction. Any enabled owner may revoke any token.
func (db *DB) RevokeAPIToken(ctx context.Context, id int64, actor AccountActor) (*APIToken, error) {
	if err := validateAccountActor(actor); err != nil {
		return nil, err
	}
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: begin API token revocation: %w", err)
	}
	defer tx.Rollback()
	actor, err = resolveAccountOwnerOn(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	token, err := scanAPIToken(tx.QueryRowContext(ctx, `SELECT `+apiTokenColumns+`
`+apiTokenFrom+` WHERE t.id=?`, id))
	if err != nil {
		return nil, err
	}
	// A marker deleted while its token survived would turn an assistant
	// token into a live script token: both deletes must remove exactly what
	// was read.
	marker := int64(0)
	if token.Assistant {
		marker = 1
	}
	if _, err := execRows(ctx, tx, marker, "revoke assistant token", `DELETE FROM mcp_tokens WHERE token_id=?`, id); err != nil {
		return nil, err
	}
	if _, err := execRows(ctx, tx, 1, "revoke API token", `DELETE FROM api_tokens WHERE id=?`, id); err != nil {
		return nil, err
	}
	owner, err := adminByIDIncludingDeletedOn(ctx, tx, token.AdminID)
	if err != nil {
		return nil, err
	}
	if err := appendAccountAudit(ctx, tx, "auth.api_token_revoked", actor, owner, map[string]any{
		"token_id": token.ID, "token_name": token.Name, "role": token.Role, "reason": "revoked",
		"assistant": token.Assistant,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("store: commit API token revocation: %w", err)
	}
	return token, nil
}

// execRows runs one write in tx and requires it to have changed exactly want
// rows: a write a trigger ignored succeeds with no row changed, and the
// transaction must not commit as if it had happened.
func execRows(ctx context.Context, tx *adminTx, want int64, what, query string, args ...any) (sql.Result, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	if n != want {
		return nil, fmt.Errorf("store: %s changed %d rows, want %d", what, n, want)
	}
	return res, nil
}

// revokeAccountAPITokensOn deletes every token of one account inside an
// account-change transaction, with one audit row per token naming why. An
// account change that ends the account's sessions must not leave a standing
// credential behind it.
func revokeAccountAPITokensOn(ctx context.Context, tx *adminTx, actor AccountActor,
	owner *Admin, reason string) error {
	rows, err := tx.conn.QueryContext(ctx, `SELECT t.id,t.name,t.role,m.token_id IS NOT NULL
FROM api_tokens t LEFT JOIN mcp_tokens m ON m.token_id=t.id WHERE t.admin_id=? ORDER BY t.id`, owner.ID)
	if err != nil {
		return fmt.Errorf("store: read account API tokens: %w", err)
	}
	type revoked struct {
		id        int64
		name      string
		role      AccountRole
		assistant bool
	}
	var tokens []revoked
	for rows.Next() {
		var token revoked
		if err := rows.Scan(&token.id, &token.name, &token.role, &token.assistant); err != nil {
			rows.Close()
			return fmt.Errorf("store: read account API tokens: %w", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("store: read account API tokens: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: read account API tokens: %w", err)
	}
	if len(tokens) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_tokens WHERE token_id IN (
SELECT id FROM api_tokens WHERE admin_id=?)`, owner.ID); err != nil {
		return fmt.Errorf("store: revoke account assistant tokens: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM api_tokens WHERE admin_id=?`, owner.ID)
	if err != nil {
		return fmt.Errorf("store: revoke account API tokens: %w", err)
	}
	// Each deleted token needs its own audit row: refuse if the set read above
	// is not exactly the set deleted.
	if n, err := res.RowsAffected(); err != nil || n != int64(len(tokens)) {
		return fmt.Errorf("store: revoke account API tokens: deleted %d of %d listed (%v)", n, len(tokens), err)
	}
	for _, token := range tokens {
		if err := appendAccountAudit(ctx, tx, "auth.api_token_revoked", actor, owner, map[string]any{
			"token_id": token.id, "token_name": token.name, "role": token.role, "reason": reason,
			"assistant": token.assistant,
		}); err != nil {
			return err
		}
	}
	return nil
}

// AuthenticateAPIToken resolves a presented secret's digest. Unknown, expired
// and account-unavailable tokens all return ErrAPITokenInvalid.
func (db *DB) AuthenticateAPIToken(ctx context.Context, secretHash []byte,
	now time.Time) (*APITokenPrincipal, error) {
	if len(secretHash) != 32 {
		return nil, ErrAPITokenInvalid
	}
	var principal APITokenPrincipal
	token := &principal.Token
	err := db.sql.QueryRowContext(ctx, `SELECT `+apiTokenColumns+`,a.role
`+apiTokenFrom+`
WHERE t.secret_hash=? AND a.enabled=1 AND a.deleted_at IS NULL`, secretHash).Scan(
		&token.ID, &token.AdminID, &token.OwnerUsername, &token.Name, &token.Role,
		&token.CreatedAt, &token.ExpiresAt, &token.LastUsedAt, &token.Assistant, &principal.AccountRole)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAPITokenInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("store: authenticate API token: %w", err)
	}
	if !ValidAPITokenCeiling(token.Role) || !principal.AccountRole.Valid() {
		return nil, errors.New("store: API token row has an invalid role")
	}
	if now.Unix() >= token.ExpiresAt {
		return nil, ErrAPITokenInvalid
	}
	return &principal, nil
}

// MarkAPITokenFirstUse records a token's first authenticated request and its
// audit row together, and reports whether this call was the first. Concurrent
// first requests produce exactly one audit row. addr is the socket peer;
// forwardedFor, when not empty, is the client address a trusted proxy
// reported, recorded under its own name.
func (db *DB) MarkAPITokenFirstUse(ctx context.Context, id int64, now time.Time,
	addr, forwardedFor string) (bool, error) {
	tx, err := db.beginAdminTx(ctx)
	if err != nil {
		return false, fmt.Errorf("store: begin API token first use: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE api_tokens SET last_used_at=? WHERE id=? AND last_used_at IS NULL`, now.Unix(), id)
	if err != nil {
		return false, fmt.Errorf("store: record API token first use: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, err
	} else if n == 0 {
		return false, nil
	}
	token, err := scanAPIToken(tx.QueryRowContext(ctx, `SELECT `+apiTokenColumns+`
`+apiTokenFrom+` WHERE t.id=?`, id))
	if err != nil {
		return false, err
	}
	detail := map[string]any{
		"token_id": token.ID, "token_name": token.Name, "role": token.Role,
		"admin_id": token.AdminID, "username": token.OwnerUsername, "assistant": token.Assistant,
	}
	if addr != "" {
		detail["addr"] = addr
	}
	if forwardedFor != "" {
		detail["forwarded_for"] = forwardedFor
	}
	audit, encoded, err := normalizeEvent(Event{
		Category: "audit", Severity: "info", Event: "auth.api_token_first_used", Detail: detail,
	})
	if err != nil {
		return false, fmt.Errorf("store: build API token audit event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(audit, encoded)...); err != nil {
		return false, fmt.Errorf("store: append API token audit event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("store: commit API token first use: %w", err)
	}
	return true, nil
}

// APITokenCurrent reports whether a token still exists, is unexpired at now and
// belongs to an account that can sign in. A request admitted on a token checks
// it again here before it starts a router write it will not abandon.
func (db *DB) APITokenCurrent(ctx context.Context, id int64, now time.Time) (bool, error) {
	var n int
	if err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*)
FROM api_tokens t JOIN admins a ON a.id=t.admin_id
WHERE t.id=? AND t.expires_at>? AND a.enabled=1 AND a.deleted_at IS NULL`, id, now.Unix()).Scan(&n); err != nil {
		return false, fmt.Errorf("store: recheck API token: %w", err)
	}
	return n == 1, nil
}

// TouchAPIToken advances last_used_at. It is presence metadata, written at
// most once per interval by the caller rather than on every request.
func (db *DB) TouchAPIToken(ctx context.Context, id int64, now time.Time) error {
	if _, err := db.sql.ExecContext(ctx,
		`UPDATE api_tokens SET last_used_at=? WHERE id=? AND last_used_at IS NOT NULL AND last_used_at<?`,
		now.Unix(), id, now.Unix()); err != nil {
		return fmt.Errorf("store: touch API token: %w", err)
	}
	return nil
}

// RevokePortableRestoreAPITokens applies only to the disposable restored
// database. Copying a controller must not copy a standing API credential. The
// artifact is untrusted until validated, so any trigger (one could swallow the
// DELETE or write a token back later) is refused, and the table is checked
// empty afterwards. Each removed token gets an audit row in the restored
// history, so the restored controller records how many credentials it lost.
func (db *DB) RevokePortableRestoreAPITokens(ctx context.Context) (int, error) {
	if err := RefuseTriggers(ctx, db.sql); err != nil {
		return 0, err
	}
	return revokeAllAPITokens(ctx, db.sql, "portable_restore")
}

// revokeAllAPITokens deletes every token with one audit row per token, in one
// transaction, and proves the table empty before committing.
func revokeAllAPITokens(ctx context.Context, sqldb *sql.DB, reason string) (int, error) {
	tx, err := sqldb.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin API token purge: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.admin_id,t.name,t.role,m.token_id IS NOT NULL
FROM api_tokens t LEFT JOIN mcp_tokens m ON m.token_id=t.id ORDER BY t.id`)
	if err != nil {
		return 0, fmt.Errorf("store: read API tokens to purge: %w", err)
	}
	type purged struct {
		id, adminID int64
		name, role  string
		assistant   bool
	}
	var tokens []purged
	for rows.Next() {
		var token purged
		if err := rows.Scan(&token.id, &token.adminID, &token.name, &token.role, &token.assistant); err != nil {
			rows.Close()
			return 0, fmt.Errorf("store: read API tokens to purge: %w", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("store: read API tokens to purge: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("store: read API tokens to purge: %w", err)
	}
	// Explicitly, rather than by the cascade alone: this also runs on files
	// opened outside the normal pragmas.
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_tokens`); err != nil {
		return 0, fmt.Errorf("store: purge assistant tokens: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM api_tokens`)
	if err != nil {
		return 0, fmt.Errorf("store: purge API tokens: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != int64(len(tokens)) {
		return 0, fmt.Errorf("store: purge API tokens: deleted %d of %d listed (%v)", n, len(tokens), err)
	}
	var left int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens`).Scan(&left); err != nil {
		return 0, fmt.Errorf("store: count purged API tokens: %w", err)
	}
	if left != 0 {
		return 0, fmt.Errorf("store: %d API tokens survived the purge", left)
	}
	for _, token := range tokens {
		audit, encoded, err := normalizeEvent(Event{
			Category: "audit", Severity: "warning", Event: "auth.api_token_revoked",
			Detail: map[string]any{
				"token_id": token.id, "token_name": token.name, "role": token.role,
				"target_admin_id": token.adminID, "reason": reason, "assistant": token.assistant,
			},
		})
		if err != nil {
			return 0, fmt.Errorf("store: build API token purge audit: %w", err)
		}
		if _, err := tx.ExecContext(ctx, appendEventSQL, eventInsertArgs(audit, encoded)...); err != nil {
			return 0, fmt.Errorf("store: append API token purge audit: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit API token purge: %w", err)
	}
	return len(tokens), nil
}

// OfflineRecovery is what RevokeAllAPITokensOffline did.
type OfflineRecovery struct {
	// TokensRemoved is how many API tokens were removed.
	TokensRemoved int
	// MQTTPaused: MQTT publishing or Home Assistant discovery had been on.
	MQTTPaused bool
	// AdGuardHistoryPaused: the AdGuard Home history schedule had been on.
	AdGuardHistoryPaused bool
	// SNMPPaused: at least one SNMP target had been on.
	SNMPPaused bool
}

// RevokeAllAPITokensOffline removes every API token from a stopped
// controller's database file, turns MQTT publishing, Home Assistant
// discovery, the AdGuard Home history schedule and SNMP polling off, and
// gives discovery a new identifier. It is the supported step after putting a filesystem copy
// back: the copy holds every token that existed when it was taken, including
// ones revoked since, whether it was publishing to the owner's broker or
// polling AdGuard Home with the saved credentials, and the original's
// discovery identifiers; an ordinary startup cannot tell that the files were
// restored. The caller must hold the data directory's process lock. It opens
// no keyring and needs no passphrase: it touches only the token table, the
// MQTT flags and identifiers, the AdGuard Home history schedule's on/off
// flag and revision, the SNMP targets' on/off flags and revisions, and the
// audit history.
func RevokeAllAPITokensOffline(ctx context.Context, driverName, path string) (_ OfflineRecovery, retErr error) {
	existing, err := existingDatabase(path)
	if err != nil {
		return OfflineRecovery{}, err
	}
	if !existing {
		return OfflineRecovery{}, fmt.Errorf("store: no controller database at %s", path)
	}
	dsn, err := dsnWithPragmas(path)
	if err != nil {
		return OfflineRecovery{}, err
	}
	sqldb, err := sql.Open(driverName, dsn)
	if err != nil {
		return OfflineRecovery{}, fmt.Errorf("store: open %s: %w", path, err)
	}
	sqldb.SetMaxOpenConns(1)
	defer func() { retErr = errors.Join(retErr, sqldb.Close()) }()
	current, err := currentSchema(ctx, sqldb)
	if err != nil {
		return OfflineRecovery{}, err
	}
	if current != schemaVersion {
		return OfflineRecovery{}, fmt.Errorf("store: database is at schema v%d; this build purges tokens only at v%d. "+
			"Use the oonfeewrtd binary that matches the database", current, schemaVersion)
	}
	if err := verifyCurrentSchema(ctx, sqldb); err != nil {
		return OfflineRecovery{}, err
	}
	if err := RefuseTriggers(ctx, sqldb); err != nil {
		return OfflineRecovery{}, err
	}
	var done OfflineRecovery
	if done.TokensRemoved, err = revokeAllAPITokens(ctx, sqldb, "offline_recovery"); err != nil {
		return OfflineRecovery{}, err
	}
	if done.MQTTPaused, err = pauseMQTTOffline(ctx, sqldb); err != nil {
		return done, err
	}
	if done.AdGuardHistoryPaused, err = pauseAdGuardHistoryOffline(ctx, sqldb); err != nil {
		return done, err
	}
	done.SNMPPaused, err = pauseSNMPOffline(ctx, sqldb)
	return done, err
}

// APITokenCount reports how many token rows exist. Restore preparation uses it
// to prove the snapshot it hands to promotion carries none.
func (db *DB) APITokenCount(ctx context.Context) (int, error) {
	var n int
	if err := db.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count API tokens: %w", err)
	}
	return n, nil
}

// APITokenDigest is what the API's limiter needs to recognise a live token
// before its lookup. A digest of a 256-bit secret is not a credential.
type APITokenDigest struct {
	ID        int64
	AdminID   int64
	Hash      []byte
	ExpiresAt int64
}

// ActiveAPITokenDigests lists the unexpired tokens of accounts that can sign
// in. It is bounded by MaxAPITokens.
func (db *DB) ActiveAPITokenDigests(ctx context.Context, now time.Time) ([]APITokenDigest, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT t.id,t.admin_id,t.secret_hash,t.expires_at
FROM api_tokens t JOIN admins a ON a.id=t.admin_id
WHERE t.expires_at>? AND a.enabled=1 AND a.deleted_at IS NULL
ORDER BY t.id LIMIT ?`, now.Unix(), MaxAPITokens)
	if err != nil {
		return nil, fmt.Errorf("store: list API token digests: %w", err)
	}
	defer rows.Close()
	var out []APITokenDigest
	for rows.Next() {
		var d APITokenDigest
		if err := rows.Scan(&d.ID, &d.AdminID, &d.Hash, &d.ExpiresAt); err != nil {
			return nil, fmt.Errorf("store: list API token digests: %w", err)
		}
		if len(d.Hash) != 32 {
			return nil, errors.New("store: API token row has a malformed digest")
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// APITokenRequestEvent is the audit event of one change made with a token. It
// has its own retention budget (Retention.MaxAPITokenRequestEvents), so a busy
// integration cannot push lifecycle records out of the audit history.
const APITokenRequestEvent = "auth.api_token_request"

// AppendAPITokenRequestAudit writes the record of a token request before the
// request runs and returns its id, so the outcome can be added afterwards.
func (db *DB) AppendAPITokenRequestAudit(ctx context.Context, detail map[string]any) (int64, error) {
	audit, encoded, err := normalizeEvent(Event{
		Category: "audit", Severity: "info", Event: APITokenRequestEvent, Detail: detail,
	})
	if err != nil {
		return 0, fmt.Errorf("store: build API token request audit: %w", err)
	}
	res, err := db.sql.ExecContext(ctx, appendEventSQL, eventInsertArgs(audit, encoded)...)
	if err != nil {
		return 0, fmt.Errorf("store: append API token request audit: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: read API token request audit id: %w", err)
	}
	return id, nil
}

// RecordAPITokenRequestOutcome adds the HTTP status a token request ended
// with to its audit row.
func (db *DB) RecordAPITokenRequestOutcome(ctx context.Context, id int64, status int) error {
	if _, err := db.sql.ExecContext(ctx, `UPDATE events SET detail_json=json_set(detail_json,'$.status',?)
WHERE id=? AND event=?`, status, id, APITokenRequestEvent); err != nil {
		return fmt.Errorf("store: record API token request outcome: %w", err)
	}
	return nil
}

// RefuseTriggers fails if the database defines any trigger. The controller's
// schema defines none, and in an imported database one could undo a purge or
// write a credential back after validation, for example when startup records
// the restore in the event history.
func RefuseTriggers(ctx context.Context, q schemaInspector) error {
	var n int
	var names sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*), group_concat(name, ', ') FROM sqlite_master
WHERE type='trigger'`).Scan(&n, &names); err != nil {
		return fmt.Errorf("store: inspect triggers: %w", err)
	}
	if n != 0 {
		return fmt.Errorf("store: database defines %d unexpected trigger(s): %s", n, names.String)
	}
	return nil
}

// ProbeNoTriggers runs RefuseTriggers on a database file read-only, before
// anything (migration included) writes to it.
func ProbeNoTriggers(ctx context.Context, driverName, path string) (retErr error) {
	db, err := openReadOnlySQL(ctx, driverName, path)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, db.Close()) }()
	return RefuseTriggers(ctx, db)
}

// refuseAPITokenTriggers fails if any trigger is attached to api_tokens. It is
// part of the v27 attestation every open runs.
func refuseAPITokenTriggers(ctx context.Context, q schemaInspector) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
WHERE type='trigger' AND tbl_name='api_tokens'`).Scan(&n); err != nil {
		return fmt.Errorf("store: inspect api_tokens triggers: %w", err)
	}
	if n != 0 {
		return fmt.Errorf("store: api_tokens has %d unexpected triggers", n)
	}
	return nil
}
