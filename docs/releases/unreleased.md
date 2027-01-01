# Unreleased after v0.2.0

This branch uses database schema **44 → 45**, one migration on first start.
This is a one-way upgrade: v0.2.0 refuses the migrated database. The controller
copies the schema-44 database and keyring aside before it migrates; keep the
runtime passphrase and the v0.2.0 binary or image to go back. See the
[upgrade guide](../installation/upgrades.md).

**Settings → Integrations** gains **SNMP devices**: switches and routers that
do not run OpenWrt, read over SNMP v2c. For each device the Owner adds, the
controller shows its description, uptime, processor and memory, and its ports
with link state, negotiated speed, duplex, traffic, error counts and PoE state.
A figure the device does not give is shown as unavailable, not zero.

- Off until the Owner adds a device; the migration adds one empty table and
  contacts nothing.
- Read-only: only SNMP `GET`, `GETNEXT` and `GETBULK` are sent. These devices
  are monitored, not adopted, and are listed apart from **Devices**.
- The community is encrypted with the controller keyring and never shown
  again. SNMP v2c itself sends it unencrypted.
- Readings are held in memory and are not stored.
- Read on a MikroTik RB3011 (RouterOS 6) and an Axis T8516 PoE switch, whose
  recorded answers the tests replay. Other devices are untested.
- SNMPv3, traps, discovery, and SNMP devices on the map, in statistics and in
  alerts are not included.

See [SNMP devices](../guide/integrations.md#snmp-devices).

These are development notes, not a new release tag or a claim that release
artifacts have been published. See the [v0.2.0 release notes](./v0.2.0.md) for
the current release.
