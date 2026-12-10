package store

import (
	"context"
	"fmt"
	"strings"
)

func verifySchemaV27(ctx context.Context, q schemaInspector) error {
	if err := verifyTableColumns(ctx, q, "api_tokens", []schemaColumn{
		{name: "id", typeName: "INTEGER", primaryKey: 1},
		{name: "admin_id", typeName: "INTEGER", notNull: 1},
		{name: "name", typeName: "TEXT", notNull: 1},
		{name: "secret_hash", typeName: "BLOB", notNull: 1},
		{name: "role", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'viewer'")},
		{name: "created_at", typeName: "INTEGER", notNull: 1},
		{name: "expires_at", typeName: "INTEGER", notNull: 1},
		{name: "last_used_at", typeName: "INTEGER"},
	}); err != nil {
		return fmt.Errorf("store: schema v27 attestation: %w", err)
	}
	if err := verifyForeignKeys(ctx, q, "api_tokens", []schemaForeignKey{{
		from: "admin_id", table: "admins", to: "id", onDelete: "CASCADE",
	}}); err != nil {
		return fmt.Errorf("store: schema v27 attestation: %w", err)
	}
	if err := verifyIndex(ctx, q, "api_tokens", "api_tokens_secret_hash",
		[]string{"secret_hash"}, 1, 0, ""); err != nil {
		return fmt.Errorf("store: schema v27 attestation: %w", err)
	}
	if err := verifyIndex(ctx, q, "api_tokens", "api_tokens_admin",
		[]string{"admin_id"}, 0, 0, ""); err != nil {
		return fmt.Errorf("store: schema v27 attestation: %w", err)
	}
	var definition string
	if err := q.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='api_tokens'`).Scan(&definition); err != nil {
		return fmt.Errorf("store: schema v27 attestation: read api_tokens definition: %w", err)
	}
	normalized := normalizeSchemaSQL(definition)
	checks, err := schemaCheckExpressions(normalized)
	if err != nil || !equalSchemaStrings(checks, []string{
		"length(name)>=1 and length(name)<=64",
		"length(secret_hash)=32",
		"role in ('viewer','operator','admin')",
		"expires_at>created_at",
	}) {
		return fmt.Errorf("store: schema v27 attestation: api_tokens has CHECK constraints %q", checks)
	}
	if !strings.Contains(normalized, "autoincrement") {
		return fmt.Errorf("store: schema v27 attestation: api_tokens ids could be reused")
	}
	if err := refuseAPITokenTriggers(ctx, q); err != nil {
		return fmt.Errorf("store: schema v27 attestation: %w", err)
	}
	return nil
}
