# WireGuard fixtures (Phase 33)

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
