# WireGuard fixtures (Phases 33 and 34)

Written from the printf formats in wireguard-tools `src/show.c` (tags
`v1.0.20210914` for OpenWrt 23.05 and `v1.0.20260223` for 24.10, 25.12 and
main; the three commands print the same in both), kept with line numbers in
`phase-33/refs/SOURCES.md` §3. Not captured from a router (D44): the hardware
run is listed in the Phase 33 report.

- `interfaces.txt`: `wg show interfaces`, names joined by one space and a newline (`:421-436`).
- `latest-handshakes.txt`: `wg show all latest-handshakes`, `iface\tkey\tseconds\n` per peer, `0` = never (`:335-340`).
- `transfer.txt`: `wg show all transfer`, `iface\tkey\trx\ttx\n` per peer (`:341-346`).
- `interfaces-nopeers.txt`: an interface with no peer; both `show all` reads then print nothing.
- `stderr-unable.txt`: the stderr line `show all` prints for an interface it cannot read, which it then skips (`:403`).

The keys are SHA-256 digests encoded like `key_to_base64` (44 characters,
one `=`): public-key shaped, nobody's real key. `latest-handshakes.txt` is
relative to 1764200000 (peer 1: 75 s, peer 2: 2 h, peer 3: never, wg1's
peer: 110 s).

Phase 34 adds the two tunnel reads, from the same file (line numbers for
`v1.0.20260223`; both tags in `phase-34/refs/SOURCES.md` §1):

- `endpoints.txt`: `wg show all endpoints`, `iface\tkey\tendpoint\n` per peer (`:314-323`). The endpoint is
  `getnameinfo` with `NI_NUMERICHOST | NI_NUMERICSERV` (`:106-127`): `addr:port`, `[v6addr]:port`, or `(none)`
  for a peer with no endpoint yet.
- `endpoints-v1.0.20210914.txt`: the same answer from `v1.0.20210914` (OpenWrt 23.05), which prints the
  interface name once per interface, before its first peer (`:315-317` of that tag).
- `allowed-ips.txt`: `wg show all allowed-ips`, `iface\tkey\t` then each `addr/cidr` joined by single spaces,
  or `(none)` (`:324-334`).

The addresses are documentation ranges (RFC 5737, RFC 3849) and private ranges.
