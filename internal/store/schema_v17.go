package store

import (
	"context"
	"fmt"
)

func verifyCurrentSchema(ctx context.Context, q schemaInspector) error {
	if err := verifySchemaV16(ctx, q); err != nil {
		return err
	}
	if err := verifyTableColumns(ctx, q, "device_capability_installs", []schemaColumn{
		{name: "device_id", typeName: "INTEGER", notNull: 1, primaryKey: 1},
		{name: "capability", typeName: "TEXT", notNull: 1, primaryKey: 2},
		{name: "package_manager", typeName: "TEXT", notNull: 1},
		{name: "requested_packages_json", typeName: "TEXT", notNull: 1},
		{name: "baseline_packages_json", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'[]'")},
		{name: "added_packages_json", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'[]'")},
		{name: "services_json", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("'[]'")},
		{name: "state", typeName: "TEXT", notNull: 1},
		{name: "detail", typeName: "TEXT", notNull: 1, defaultSQL: schemaDefault("''")},
		{name: "installed_at", typeName: "INTEGER"},
		{name: "updated_at", typeName: "INTEGER", notNull: 1},
	}); err != nil {
		return fmt.Errorf("store: schema v17 attestation: %w", err)
	}
	if err := verifyForeignKeys(ctx, q, "device_capability_installs", []schemaForeignKey{{
		from: "device_id", table: "devices", to: "id", onDelete: "RESTRICT",
	}}); err != nil {
		return fmt.Errorf("store: schema v17 attestation: %w", err)
	}
	if err := verifySchemaV18(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV19(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV20(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV21(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV22(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV23(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV24(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV25(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV27(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV28(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV29(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV30(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV32(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV33(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV34(ctx, q); err != nil {
		return err
	}
	// v36 attests controller_mqtt_config, which v35 created, as it now is.
	if err := verifySchemaV36(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV37(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV38(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV39(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV40(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV41(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV42(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV43(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV44(ctx, q); err != nil {
		return err
	}
	if err := verifySchemaV45(ctx, q); err != nil {
		return err
	}
	return verifySchemaV46(ctx, q)
}
