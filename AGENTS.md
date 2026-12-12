# Agent instructions

## Install or set up the relay

Read `docs/agent-setup.md` and follow its steps in order. Do not read the rest of this file for that task.

## Work on the code

- Go, standard library first. The only dependency is `modernc.org/sqlite`.
- Layout: `relay.go` (accept, forward, idle limits), `local.go` (cloud replies), `decode.go` (TLS and MQTT framing), `solax.go` (live frame decoder), `store.go` (SQLite), `web.go` and `web/index.html` (dashboard and API), `certs.go` (certificates). Protocol notes are in `docs/protocol.md`.
- Check every change with `go vet ./...` and `go test -race -count=1 ./...`.
- Tests use fake serials (`SX0000TEST001A`) and documentation IPs (`192.0.2.x`). Never put a real serial, IP address, MAC address, password or key in code, tests, docs or commits.
- Write no code comments, except doc comments in the standard Go format.
- Keep `docs/features.md` current: feature, how the user reaches it, what proves it works.
- The dashboard serves its fonts from `web/fonts`. Do not add calls to third-party hosts.
