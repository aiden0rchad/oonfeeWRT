# Unreleased after v0.1.8

This branch uses database schema **25 → 46**, with 21 ordered migrations on
first start. This is a one-way upgrade: v0.1.8 refuses the migrated database.
Take and verify a pre-upgrade backup and retain the matching schema-25
database, keyring, runtime passphrase, and v0.1.8 binary/image as a recovery unit.
A backup taken before upgrading is the way back.

Finished speed-test history grows from 3 to 500 results. Adoption ACLs add
WireGuard and thermal reads; existing devices need an acknowledged access
refresh to receive them. WireGuard polling runs every five minutes on managed
and monitor-only devices. An acknowledged refresh can separately add read-only
usteer status on managed access points, every 15 minutes.

Backup requests through a loopback proxy that supplies forwarding headers now
require exactly one `X-Forwarded-Proto: https`. The interface uses an eight-entry
navigation rail. Topology arrangement is shared controller state. This branch
also includes opt-in MQTT publishing and Home Assistant discovery, API tokens,
and ntfy, Telegram, and Web Push alert delivery.

**Settings → Networks** gains two controls. **LAN port roles** can make a LAN
port an untagged access port of one network with VLAN 2 or higher; that port
leaves VLAN 1. A port with no saved role stays a trunk. **Allow clients to
reach this router** sets the input policy of a network's firewall zone and is
off until an operator turns it on. The upgrade changes neither; saving either one changes
the controller only, until Preview and Apply.

These are development notes, not a new release tag or a claim that release
artifacts have been published. See the [upgrade guide](../installation/upgrades.md#upgrading-from-v0-1-8-unreleased)
before replacing v0.1.8. See the [v0.1.8 notes](./v0.1.8.md) for that historical release.

