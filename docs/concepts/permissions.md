---
title: Permissions and sessions
description: Controller roles, step-up authentication, sessions, and the separate router credential boundary.
---

# Permissions and sessions

oonfeeWRT v0.1.8 has local controller accounts with four enforced roles. These
are not OpenWrt accounts: controller authorization and router access are
separate boundaries.

## Role hierarchy

Higher roles include the permissions of lower roles.

| UI role | Stored value | Intended access |
|---|---|---|
| **Owner** | `owner` | Full controller access, account/session administration, portable backup and restore |
| **Administrator** | `admin` | Configure the controller, adopt/manage devices, edit site intent, Preview/Apply, and generate diagnostics; cannot manage accounts or controller backups/restores |
| **Operator** | `operator` | Read state and run approved operational actions such as RF scans, on-air verification, and controller-host speed tests; can arrange the shared topology, pins and rack, but cannot edit router configuration or accounts |
| **Read-only** | `viewer` | View controller state without configuration/account mutations |

Some sensitive event details require Administrator or Owner even though the
general event stream is readable by lower roles.

## Practical permission matrix

| Task | Read-only | Operator | Administrator | Owner |
|---|:---:|:---:|:---:|:---:|
| View dashboard, devices, clients, topology, radios, and general events | Yes | Yes | Yes | Yes |
| View site desired state and policies | Yes | Yes | Yes | Yes |
| Run controller-host speed test or cancel one | No | Yes | Yes | Yes |
| Run an acknowledged RF scan or on-air verification | No | Yes | Yes | Yes |
| Discover, inspect, choose management mode, adopt, re-probe, rename, or un-adopt a device | No | No | Yes | Yes |
| Download the sanitized compatibility report returned by Inspect | No | No | Yes | Yes |
| Correct the drawn order of a switch's ports (Ports tab; saved on the controller and audited, never sent to the router) | No | No | Yes | Yes |
| Edit WLANs, networks, zones, policies, named policy sets, groups, meshes, uplinks, or overrides | No | No | Yes | Yes |
| Preview and Apply configuration | No | No | Yes | Yes |
| Generate/download diagnostics | No | No | Yes | Yes |
| Install or roll back optional LLDP capability | No | No | Yes | Yes |
| List/manage controller accounts and their sessions | No | No | No | Yes |
| List, create, or revoke API tokens | No | No | No | Yes, recent password confirmation to create or revoke |
| Export or restore portable controller backup | No | No | No | Yes |
| Resume router writes after restore | No | No | No | Yes |

The server enforces this matrix; hiding a control in the UI is not the security
boundary.

### Permissions introduced in v0.1.6 {#additional-development-permissions}

The table includes the v0.1.6 observation workspaces and the unreleased
branch additions. Moving a feature into Settings does not grant access or
run its explicit check. The server enforces the role hierarchy.

| Task | Read-only | Operator | Administrator | Owner |
|---|:---:|:---:|:---:|:---:|
| Read Statistics, Reports, Alerts, firmware inventory, and saved integration metadata | Yes | Yes | Yes | Yes |
| Export a report CSV in the browser | Yes | Yes | Yes | Yes |
| View WireGuard peers and tunnel links, including endpoint and allowed-IP evidence | Yes | Yes | Yes | Yes |
| Arrange/reset the shared topology, edit pins or rack | No | Yes | Yes | Yes |
| Pause or resume device polling | No | No | Yes | Yes |
| Change per-port alert settings or WireGuard peer thresholds | No | No | No | Yes |
| Change the sticky-client threshold | No | No | No | Yes, recent password confirmation |
| Turn assistant access on/off or start/cancel controller self-update | No | No | No | Yes, recent password confirmation |
| Allow private-LAN ntfy destinations | No | No | No | Yes, recent password confirmation |
| Run the explicit official firmware-catalogue, AdGuard, or WireGuard check | No | No | Yes | Yes |
| Create/edit/delete alert rules or configure webhook delivery | No | No | No | Yes |
| Save/remove the AdGuard connection and credentials | No | No | No | Yes, recent password confirmation |
| Turn AdGuard Home history on or off, or change its interval | No | No | No | Yes; every change needs recent password confirmation |
| Choose the speed-test provider (Cloudflare or the Owner's LibreSpeed server) | No | No | No | Yes, recent password confirmation |
| See, save, remove, test, or turn on/off MQTT publishing | No | No | No | Yes; every change needs recent password confirmation |

The explicit firmware, AdGuard and helper-backed WireGuard checks require
Administrator or Owner. The helper check needs its own manually granted read
permission. It is separate from automatic WireGuard collection: the managed
and monitor-only adoption ACLs grant six distinct `/usr/bin/wg show` commands,
including peers, endpoints and allowed IPs, polled every five minutes with no
opt-out. Every signed-in role can view peers and tunnel evidence. See
[WireGuard peers](../guide/devices.md#read-a-devices-wireguard-peers).

The six command grants are:
`/usr/bin/wg show interfaces`,
`/usr/bin/wg show all latest-handshakes`,
`/usr/bin/wg show all transfer`,
`/usr/bin/wg show all endpoints`,
`/usr/bin/wg show all allowed-ips`, and
`/usr/bin/wg show all public-key`.
The interfaces read runs twice to check the interface list stayed stable.
An Owner can stop collection by pausing the device's polling, which stops all
its collection, or remove these exec grants from the router's controller ACL
to refuse WireGuard reads specifically. Refused reads show unavailable and are
retried at each five-minute interval; an access refresh reinstalls the grants.

This branch also adds thermal-zone list/read grants to both adoption ACLs.
Older adoptions receive these grants only through an acknowledged access
refresh. Read-only usteer `local_info` and `remote_info` grants are separate:
only an acknowledged refresh on a managed access point adds them. Once
granted, status is read every 15 minutes; monitor-only devices are excluded.
No helper, WireGuard tools or usteer package is installed by these reads.

The [isolated demo](../guide/demo.md) uses a fictional Read-only account and
refuses all checks and mutations locally. It does not grant access to a real
controller, even if its browser UI resembles one.

Inspect and its compatibility report use the same Administrator-or-Owner,
authenticated, CSRF-protected request. Export is not a second server endpoint:
the browser downloads the allowlisted report already returned in that response.
After download, controller roles no longer govern copies of the JSON file.

## First account and owner protection

The unauthenticated setup endpoint works only while no account record exists.
The first account is always an enabled Owner. Deleting accounts does not reopen
first-run setup because deleted usernames remain reserved.

The controller refuses to disable, demote, or delete the last enabled Owner.
This prevents an apparently valid account edit from leaving the controller
without anyone who can manage accounts or restore operations.

## Account rules

- Usernames are 1–64 ASCII characters.
- A username starts with a letter or digit and may then contain letters,
  digits, `.`, `_`, or `-`.
- Username comparison is case-insensitive; a deleted username remains reserved.
- Passwords are at least 12 Unicode characters and at most 1,024 bytes.
- Passwords use Argon2id hashes. The controller does not impose predictable
  composition rules such as “one symbol and one digit.”

Changing an account's password ends all sessions for that account. Disabling,
deleting, or changing a role also updates/revokes affected sessions rather than
letting old authorization continue.

## Sessions

Sessions exist only in controller memory. A controller restart signs everyone
out, including a restart performed during restore.

| Control | v0.1.8 behavior |
|---|---|
| Idle expiry | 12 hours after last use |
| Absolute expiry | 7 days after creation, even when active |
| Session cookie | `HttpOnly`, `SameSite=Strict`; `Secure` when TLS or `X-Forwarded-Proto: https` is present |
| CSRF defense | Separate same-site token cookie echoed as `X-Oonfee-CSRF` on mutations |
| Session management | Every user can view/revoke their own sessions; Owners can view/revoke another account's sessions |
| Live requests | Revocation closes the account's live channel and cancels protected in-flight requests tied to that session |

The UI displays creation time, last use, expiry, peer address, and which session
is current. Peer addresses come from the socket, not an untrusted
`X-Forwarded-For` header.

## API tokens

An API token is a credential for scripts and integrations. The client sends it
as `Authorization: Bearer <token>`; it is never a cookie. Owners create and
revoke tokens in **Settings → API tokens**, and both actions need a recent
password confirmation.

| Control | Behavior |
|---|---|
| Secret | Shown once, in the response that creates it. The controller stores only a SHA-256 digest |
| Role | Read-only unless the owner chooses Operator or Administrator. A token can never be Owner. Each request runs at the lower of the token's role and the account's current role |
| Expiry | Required; 90 days by default, at most 365 |
| Limit | 25 tokens per account and 4096 on the controller, expired ones included until revoked |
| Transport | Created and accepted only over TLS (including a reverse proxy on the same host) or a direct loopback connection; plain HTTP from another address gets `426 secure_transport_required`. A live token sent over plain HTTP is still refused, and is recorded as `auth.api_token_insecure_transport` (at most once an hour per token): its secret crossed the network in the clear, so revoke it |
| Checking | Looked up on every request, so a revoked or expired token fails on its next request. Revoking also cancels requests that are still running. A site change rechecks the token once it holds the site lock. An apply rechecks it before each router's write, and a manual neighbour push before each router's push. A refusal stops the run there: a router already being written finishes its own confirm or rollback, routers before it keep their change, and no later router is written. The apply is recorded as stopped after the last router it finished |
| CSRF | Not required for a bearer request, since a browser never adds that header by itself. Cookie sessions keep the `X-Oonfee-CSRF` check |
| Refused routes | Every route that needs a recent password confirmation, and the routes that act on the browser session itself: sign out, session and account details, password change, step-up, own sessions, and the live WebSocket |
| Rate | 60 requests at once, then 2 per second per token. From one address, ten invalid tokens within five minutes lock that address out for five minutes, except for tokens that have already been used successfully, so integrations behind one proxy keep working. At most 8 unrecognised tokens are checked at once |
| Audit | Creation, first use and revocation are recorded. Every change a token makes that its role allows also records the token, route and address first, and is refused if that record cannot be written. The address is the socket peer; behind a trusted proxy, the client address the proxy reports in `X-Forwarded-For` is recorded beside it as `forwarded_for` |

Changing, disabling or deleting an account, or changing or resetting its
password, revokes that account's tokens. A password rehash at sign-in does not.
Restoring a portable backup revokes every token in the restored database. A
filesystem copy keeps them; clear them before starting a controller on one
([Backup and restore](../operations/backups.md#putting-a-filesystem-backup-back)).
A reverse proxy in front of the controller should not log the `Authorization`
header or the body of `POST /api/v1/tokens`, which carries the new secret.
Because tokens never act as Owner, a token cannot list or manage accounts or
tokens, nor export or restore backups.

An **assistant token** is an API token made for [assistant access](../guide/assistant-access.md)
over MCP. Its role is Read only and cannot be raised. It is accepted only on
`/mcp`, and only while the owner has turned assistant access on; the REST API
refuses it with `403 assistant_token`, and `/mcp` refuses every other token.
Creating and revoking one follow the rules above and record `assistant: true`.

## Recent-password confirmation

Sensitive Owner actions require recent password authentication. Sign-in starts
the five-minute recent-authentication window; entering the current password
again refreshes that window when it has expired.

Step-up is required for:

- creating, deleting, enabling/disabling, or changing the role of accounts;
- resetting another account's password;
- revoking another account's session(s);
- starting, cancelling, or downloading a portable backup export;
- uploading and previewing a restore;
- confirming a restore;
- resuming router writes after restore;
- changing the sticky-client threshold or allowing private-LAN ntfy;
- turning assistant access on or off;
- starting or cancelling a controller self-update; and
- creating or revoking an API token. A token itself never satisfies the
  confirmation; these routes refuse every token.

v0.1.8 requires this confirmation when saving or removing AdGuard Home
connection credentials. The unreleased branch also requires it for every MQTT
publishing change: saving or removing the broker, turning publishing on or
off, or changing Home Assistant discovery. Alert
rule/delivery editing is Owner-only but does not use the recent-password gate;
do not assume all Owner endpoints have identical confirmation requirements.

Step-up confirms the controller account. Restore confirmation separately asks
for the destination controller's runtime passphrase and the backup's export
passphrase because those secrets protect different keys.

## Login and credential throttling

Sign-in failures are throttled per socket peer address. Ten failures within five
minutes cause a five-minute lockout for that address. Password work is limited
to two concurrent Argon2id derivations to bound unauthenticated memory use.

Within an authenticated session, repeated current-password failures for
credential confirmation are separately bounded: five failures within five
minutes cause a five-minute delay. Unknown usernames still incur password-hash
work so response timing does not trivially reveal account existence.

## Router credentials are not controller roles

An Administrator or Owner may be allowed to initiate adoption, but the device
administrator credential is still required for the approved SSH transaction.
That credential:

- belongs to the OpenWrt device, not the oonfeeWRT account;
- is used for read-only pre-adoption inspection and/or the explicitly approved
  bootstrap/cleanup transaction;
- is not stored by the controller; and
- does not become the steady-state polling credential.

After adoption, the controller stores its scoped `oonfeewrt` credential sealed
in SQLite. The matching keyring and runtime passphrase are required to open it.
See [Architecture](./architecture.md) and [Safety model](./safety.md).

Managed and Monitor only modes do not change controller RBAC: an Administrator
or Owner still performs adoption, ACL maintenance, and un-adoption. Monitor
only installs the distinct read-only `oonfeewrt-monitor` ACL. The mode is
an additional server-enforced device-authority fence. A monitor-only device can
be viewed by all roles, but it cannot participate in Preview/Apply or optional
LLDP install/config/remove, wireless-neighbor, or other package/config/remove
mutations even when the caller is an Owner. Existing LLDP observation remains
available.

An RF scan is different: Operator or higher may run it on a capable Managed or
Monitor only radio after explicitly acknowledging disruption. It is a
transient active observation that may interrupt clients, not permission to
persist desired or package configuration.

RBAC also cannot override the MAC-scope proof. Policy-set create/update,
direct/set **Secure** compilation, enabled MAC firewall rules, and client
block/fixed-address intent require clients proved local to the managed Gateway.
That proof must be a stored `local` observation from the currently adopted
Managed Gateway. Monitor-only observations neither satisfy nor contaminate it,
including after un-adoption. Missing proof after an upgrade, portable restore,
retention expiry, or an implausibly future-dated observation makes those
operations or Preview fail closed regardless of
account role. The authorized clear path for existing block/fixed-address intent
remains available one client at a time.

v0.1.3's effective-WAN observation is background collection, not an interactive
account action. The scoped router credential calls `network.interface dump` and
the pre-existing ACL grant for `/sbin/ip -4 route show table all`. The command
is read-only, and upgrading a router already adopted by v0.1.2 requires neither
an ACL refresh nor a device-administrator credential.

v0.1.4 adds a separate read-only router-clock observation. New adoptions include
`luci.getUnixtime` and the compatibility fallback `luci.getLocaltime` in the
reviewed access payload. Devices adopted before v0.1.4 keep ordinary polling,
Apply, and WAN observation without any access change; only router-clock status
requires an Administrator or Owner to supply the device-administrator credential
and approve the updated payload. The refresh does not set the clock, alter NTP,
or require re-adoption.

## Deployment implications

The v0.1.8 listener is plain HTTP. Cookies are marked `Secure` only when the
request is TLS or the reverse proxy supplies `X-Forwarded-Proto: https`.
Therefore:

- bind directly to loopback for local use;
- use a trusted reverse proxy for remote browser access;
- preserve WebSocket upgrades and `X-Forwarded-Proto`;
- do not expose port 8080 directly to the Internet; and
- do not treat account roles as protection for an untrusted host or stolen data
  directory.

For deployment details, see [Requirements](../reference/requirements.md) and
[`INSTALL.md`](../INSTALL.md).
