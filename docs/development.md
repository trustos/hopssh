# hopssh — Developer Guide

## Prerequisites

- Go 1.26+ (`go version`)
- Node.js 20+ (`node --version`) — for frontend
- `make` (pre-installed on macOS/Linux)
- Optional: Docker (for containerized builds)
- No sqlc install needed: `make generate` and `make sqlc-check` run sqlc v1.30.0 with `go run` (downloaded the first time; needs a C compiler)
- No swag install needed either: `make swagger` and `make swagger-check` run it with `go run`

## First-Time Setup

```bash
git clone git@github.com:trustos/hopssh.git
cd hopssh
make setup    # downloads Go dependencies
```

## Building

```bash
# Go binaries only (fast, for backend development):
make build

# Everything — frontend + Go binaries (for production / full testing):
make build-all

# Cross-compile for Linux:
make build-linux                  # linux/amd64
make build-linux GOARCH=arm64     # linux/arm64

# Outputs:
#   ./hop-agent    — agent + client binary
#   ./hop-server   — control plane (API + web UI + lighthouse + relay + DNS)
```

The Makefile bakes `buildinfo.Version` (from `git describe --tags --dirty`),
`buildinfo.Commit` (from `git rev-parse --short HEAD`), and `buildinfo.ClientType`
(`cli` for `make build`, `desktop` for `make dev-deploy-desktop` / CI's
`release-desktop.yml`) via `-ldflags`. Without these, the agent reports version
`dev` and the desktop UI's header shows `vdev`. `dev-deploy-desktop.sh` mirrors
the CI ldflags so dev-deployed builds are indistinguishable from CI ones at the
status-reporting layer.

### Agent on your Macs (`make dev-deploy`)

`scripts/dev-deploy.sh` builds `hop-agent` and replaces the installed one on this
Mac, and on another Mac if you name it. The dev-deploy scripts name no machine of
yours; the settings come from the environment:

| Variable | Effect |
|---|---|
| `LAPTOP_HOST` | ssh host of another Mac to deploy to. Unset: that Mac is skipped. |
| `LAPTOP_USER` | its ssh user. Unset: ssh's default. |
| `SKIP_LOCAL=1` | do not deploy to this Mac. |
| `SKIP_LAPTOP=1` | do not deploy to `LAPTOP_HOST`. |
| `DRY_RUN=1` | print the commands, run none (no build, no sudo, no ssh). |

```bash
make dev-deploy                                                  # this Mac
LAPTOP_HOST=mac.example.invalid LAPTOP_USER=me make dev-deploy   # and another
DRY_RUN=1 LAPTOP_HOST=mac.example.invalid make dev-deploy        # show, do not run
```

Each Mac gets the install script's steps: the agent is copied to `hop-agent.new`
beside the installed one, signed ad hoc, renamed over it with `mv -f`, and the
service is restarted with `launchctl kickstart -k system/com.hopssh.agent`. The
installed file is never copied over, because a running file keeps the signature
the kernel loaded for it
(`docs/wiki/incidents/2026-12-14-mbp-agent-copied-over-while-running.md`).

### Desktop client (macOS Tauri 2)

```bash
# Build + ship .app to this Mac in ~2 min (and to LAPTOP_HOST, if set):
make dev-deploy-desktop

# Override:
LAPTOP_HOST=mac.example.invalid make dev-deploy-desktop   # custom laptop host
SKIP_LAPTOP=1 make dev-deploy-desktop                # local-only
SKIP_LOCAL=1 make dev-deploy-desktop                 # laptop-only
```

`LAPTOP_HOST` and `LAPTOP_USER` are read from the environment, as for `make
dev-deploy`. Unset `LAPTOP_HOST`, the other Mac is skipped.

`dev-deploy-desktop.sh` does: universal `hop-agent` build (arm64+amd64 lipo) →
`tauri build --bundles app` → replace bundled binary → re-sign (real ad-hoc
inner + deep-sign bundle, NOT linker-signed — matters for AMFI under launchd) →
tar + install on Mac mini via `ditto --noextattr` (strips quarantine xattrs that
break LaunchDaemon AMFI) → SCP + install on laptop → `open` on each. Ship cycle
~2 min for both Macs.

### End-to-end tests

`make test` also runs the real `hop-server` and the real agent against each other
(about 6 minutes; needs UDP 42001 free, no root). To run only those:

```bash
go test -mod=vendor ./internal/api ./cmd/agent -run TestE2E -v
```

`go test -short` skips them. Before a release, run the upgrade test against the version
that is out there (a directory with its `hop-server` and `hop-agent`, how to build them is
on the page below):

```bash
HOP_E2E_OLD=<dir> go test -mod=vendor ./cmd/agent -run TestE2E_Upgrade -v
```

How they work, what they cover and how to pin a known
gap: `docs/wiki/concepts/e2e-tests.md`. A new `/api` route must be added to the table
in `TestE2E_Access` (who may call it), or that test fails.

### Tripwire test pattern

Two flavors of "tripwire" tests guard load-bearing invariants from silent
regression:

1. **Source-scan tripwires** — open a `.go` / `.rs` / `.json` source file and
   `grep`-style assert presence/order of specific tokens. Cheap, no runtime
   cost, catch reorder regressions ordinary unit tests miss. Examples:
   `cmd/agent/renew_reload_source_test.go` (asserts `oldSvc.Close()` appears
   before `startNebulaByModeFn(`),
   `clients/desktop/src-tauri/src/lib.rs::tests::tauri_conf_has_no_declarative_tray_icon`
   (asserts `tauri.conf.json` doesn't reintroduce the duplicate-tray bug).

2. **Behavior tripwires** — exercise the real code path against a fake/test
   scaffold and assert observable invariants. Required when source-scan is
   insufficient (e.g. variable-expansion behavior in privileged shells —
   see `revert_command_bakes_console_user_at_build_time` after we got burned
   by a source-scan tripwire that asserted `"$SUDO_USER"` was present in the
   script string while the runtime `chown` was a silent no-op).

**Rule:** when a class of bug is platform-specific or env-dependent, ship BOTH
layers. The source-scan catches code-review reorder regressions; the behavior
test catches runtime semantic regressions. Either alone gives false confidence
in production (per the v0.10.56 incident — see CLAUDE.md `osascript SUDO_USER`
entry).

## Running Locally

```bash
# Terminal 1: Start the control plane
./hop-server

# Server starts on :9473 with data in ./data/
# Dashboard at http://localhost:9473
# API at http://localhost:9473/api/*

# Terminal 2: Frontend dev with hot reload (optional)
cd frontend && npm run dev
# Dev server at http://localhost:5173, proxies /api/* to :9473
```

### Optional: GitHub OAuth login

The dashboard's "Continue with GitHub" button is enabled when the
control plane is configured with a GitHub OAuth app. Without these
env vars the button is hidden — email/password login still works.

```bash
# 1. Register an OAuth app at https://github.com/settings/developers
#    Authorization callback URL: <your-endpoint>/api/auth/github/callback
#    Example: https://hopssh.com/api/auth/github/callback
# 2. Set the credentials before starting hop-server:
export HOPSSH_GITHUB_CLIENT_ID="Iv1.abc123..."
export HOPSSH_GITHUB_CLIENT_SECRET="..."
./hop-server --endpoint https://your.endpoint
```

The OAuth flow:
1. User clicks **Continue with GitHub** on `/login`.
2. Browser → `/api/auth/github/start` (sets short-lived state cookie, 302 to GitHub).
3. GitHub → user authorises → 302 to `/api/auth/github/callback?code=…&state=…`.
4. Server verifies state cookie matches, exchanges code for access token, fetches `/user` + `/user/emails`, looks up by GitHub ID (or email fallback for legacy accounts), creates session, 302 to original `?redirect=…` path.

Existing email-registered users get their GitHub account auto-linked
on first OAuth login — same email = same hopssh user. Brand-new
users are created with a synthetic placeholder password (forces them
back through OAuth on subsequent logins).

### Testing the mesh locally

For local mesh testing, you need the control plane to have a reachable IP.
Using `localhost` works for the API but not for Nebula mesh connections.

```bash
# Start with your local IP as the endpoint:
./hop-server --endpoint http://192.168.1.100:9473

# Enroll an agent (on the same machine for testing):
echo '<token>' | sudo ./hop-agent enroll --token-stdin --endpoint http://192.168.1.100:9473

# Join as a client:
./hop-agent client join --network <id> --endpoint http://192.168.1.100:9473
```

## Project Structure

Phase NN (2026-05-09) extracted client-lifecycle Go from `cmd/agent/` into a new `internal/client/` package so iOS + Android via gomobile become possible. `cmd/agent/` is now a thin shell.

```
cmd/
  agent/                Agent + client binary entry (~9 thin-shell files)
    main.go             Subcommand dispatch: serve, enroll, client, leave, status, ...
                        runServe constructs *client.Client and wires HTTP via InstanceHTTPHook
    proxy.go            HTTP proxy handler (mux-attached: /proxy/*)
    shell_unix.go       Interactive WebSocket terminal (mux-attached: /shell)
    shell_windows.go    ConPTY equivalent for Windows
    migration.go        QUIC connection-migration probe subcommand
  server/
    main.go             Control plane entry point

internal/
  client/               BUILT (Phase NN) — shared agent-lifecycle substrate (~22k LOC, 89 files)
    api.go              FFI-clean public API: Client, Config, EnrollOptions, Snapshot, ...
    api_constraints_test.go  gomobile-compat tripwires (no chan/func/interface{} fields)
    client.go           Client.connect / Client.startInstance (was main.go::tryStartMeshInstance)
    enroll.go           Device flow + token + bundle enrollment (RunEnroll exported entry)
    enrollments.go      enrollmentRegistry + atomic save + .bak fallback
    instance.go         meshInstance lifecycle (runCtx, watchdog stamps, restartFn)
    nebula.go           meshService abstraction over Nebula, watchNetworkChanges, ensureP2PConfig
    renew.go            Cert renewal + heartbeat POST + reloadNebula
    keepalive.go        Mesh keepalive watchdog (v0.10.36)
    watcher_watchdog.go Phase DD watcher-wedge detector
    peerstate.go, peer_cache.go, self_endpoints.go, path_quality.go, clock_check.go
    endpoint_probe.go, relay_state.go, serverset.go
    dns.go, dns_darwin.go, dns_linux.go, dns_other.go, dns_windows.go, dnsproxy_windows.go
    clipboard.go        Phase L per-(device, network) clipboard sync (shared loop)
    clipboard_darwin.go, clipboard_other.go   the OS boards (pbpaste; none)
    privilege_unix.go, privilege_windows.go, wintun_*.go
    legacy_migrate.go, migrate.go, migrate_chown_*.go
    service.go, service_other.go, service_windows.go (RunAgentInstall etc.)
    uninstall.go        RunAgentUninstall
    cli_help.go, cli_info.go, cli_status.go, cli_leave.go, cli_join.go, cli_update.go
    local_api.go        Loopback HTTP API on 127.0.0.1 (StartLocalAPI exported)
    pprof.go            Optional loopback pprof listener

  api/                  HTTP handlers
    router.go           Route definitions + middleware wiring
    auth.go             Register, login, logout, me
    networks.go         Network CRUD (creates lighthouse instances)
    enroll.go           Node enrollment + token management
    device.go           Device authorization flow (RFC 8628)
    bundles.go          Pre-bundled tarball generation
    proxy.go            Agent proxy: health, shell, exec, port forwards, node delete
    renew.go            Certificate renewal + heartbeat endpoint
    dns.go              DNS record management (planned)
    peers.go            Peer connectivity status (planned)
    events.go           Real-time WebSocket event hub
    network_events.go   Persistent activity log history endpoint
    audit.go            Audit log search endpoints
    types.go            Request/response DTOs + helpers
  auth/
    middleware.go        Session auth middleware
    ratelimit.go         Per-IP rate limiter (token bucket)
  authz/
    authz.go            Authorization checks (CanAccessNetwork — future: teams)
  crypto/
    crypto.go           AES-256-GCM encrypt/decrypt
  db/
    db.go               SQLite connection pools + migration runner
    resilience.go        ResilientDB wrapper (lock retry with backoff)
    users.go            UserStore
    sessions.go          SessionStore (SHA-256 hashed tokens)
    networks.go          NetworkStore (encrypted CA/server keys)
    nodes.go             NodeStore (encrypted tokens, hashed enrollment tokens, atomic claims)
    device_codes.go      DeviceCodeStore (hashed codes, collision retry)
    bundles.go           BundleStore (hashed download tokens, single-use)
    audit.go             AuditStore (buffered flush, 2s / 100-entry batch)
    network_events.go    NetworkEventStore (persistent activity log) + StartStatusTransitionSweeper
    dns_records.go       DNSRecordStore (planned)
    queries/             SQL query files (sqlc source)
    dbsqlc/              Generated Go code (sqlc output — do not edit)
    migrations/          SQL migration files
  frontend/
    embed.go            Embeds built frontend SPA into Go binary
  mesh/
    network_manager.go   Persistent per-network Nebula instances (planned)
    mesh.go              Legacy ephemeral tunnel manager (being replaced)
    forward.go           TCP port forwarding (half-close)
    dns.go               Mesh DNS server (planned)
  pki/
    pki.go              Nebula CA generation + cert issuance
    subnet.go            Subnet/IP allocation helpers

frontend/               Svelte 5 SPA
  src/
    routes/             SvelteKit pages (login, dashboard, network, terminal, device)
    lib/
      api/client.ts     Typed API client (all endpoints)
      stores/            Auth + theme stores (Svelte 5 runes)
      terminal/shell.ts  xterm.js + WebSocket helper
      types/api.ts       TypeScript interfaces matching Go DTOs
      components/        App sidebar, shadcn-svelte components
  svelte.config.js      adapter-static (SPA), runes mode
  vite.config.ts        Dev proxy /api → :9473 (ws: true)
```

## Dependency Management

Dependencies are managed via Go modules (no vendoring).

```bash
# Add/update a dependency:
go get github.com/some/package@v1.2.3
go mod tidy

# Regenerate sqlc code after modifying .sql files:
make generate
```

### Nebula Vendor Patches

hopssh vendors `slackhq/nebula` and applies patches from `patches/` on top.
No fork — patches are applied in sequence via `make patch-vendor`.

```bash
make setup          # vendors + applies patches
make patch-vendor   # re-apply patches after manual vendor changes
```

**Current patches (10):**

| # | Patch | Category |
|---|---|---|
| 01 | `graceful-shutdown.patch` — fix `os.Exit(2)` on service close (upstream PR #1375) | Bug fix |
| 02 | `testreply-panic-fix.patch` — nil-pointer panic in handshake test-reply | Bug fix |
| 03 | `tun-darwin-read-buffer.patch` — eliminate per-packet heap allocation | Perf (alloc) |
| 04-08 | `batch-udp-darwin` / `batch-tun-darwin` / `batch-listenin` / `conn-flush-interface` — `sendmsg_x`/`recvmsg_x` batch syscalls on macOS, pure Go, no CGO | Perf (Darwin) |
| 09-10 | `priority-queue-darwin` — 2-lane control/data priority queue in send path | Perf (Darwin) |

See [`patches/README.md`](../patches/README.md) for the full inventory,
upstream plan, and retention rationale for each patch.

#### Upgrading Upstream Nebula

```bash
# Update the version in go.mod, re-vendor, re-apply patches:
go get github.com/slackhq/nebula@v1.X.Y
make vendor          # vendors + patches
go build ./...       # verify patches still apply cleanly
```

#### Performance Profiling

```bash
# CPU profile during load (30 seconds)
curl -H "Authorization: Bearer <token>" \
  "http://<mesh-ip>:41820/debug/pprof/profile?seconds=30" > cpu.prof
go tool pprof cpu.prof

# Heap snapshot
curl -H "Authorization: Bearer <token>" \
  "http://<mesh-ip>:41820/debug/pprof/heap" > heap.prof
```

### sqlc

SQL queries live in `internal/db/queries/*.sql`, the schema in `internal/db/migrations/`. After editing either, regenerate:

```bash
make generate    # runs sqlc
```

Generated code goes to `internal/db/dbsqlc/`. Never edit generated files. `make sqlc-check` fails when the generated code does not match the migrations and the queries; CI and `make preflight` run it. A migration counts too: 008 to 013 added tables and columns without regenerating, so the next `make generate` would have changed the return types of two queries.

## Docker

```bash
docker build -t hopssh .
docker run -p 9473:9473 -p 42001-42100:42001-42100/udp -v hopssh-data:/data hopssh
```

The Dockerfile has three stages:
1. **Node.js** — builds the Svelte frontend
2. **Go** — downloads deps via module cache, copies frontend, builds static binaries
3. **Debian slim** — minimal runtime with ca-certificates

## CI

Four workflows in `.github/workflows/`:
- `ci.yml`, on each pull request and push to main. A pull request runs vet, the patches, sqlc, the API docs and vulnerabilities; the dashboard and the binaries; the Go suite on Linux in seven shards (`make test SHARD=N`); the race detector without the end-to-end tests; the kernel-TUN and root tests; Windows without the end-to-end tests (one smoke); the desktop app on Linux and Windows; the gomobile check. The lab's parts 2 and 3, the darwin gate (`darwin`, one job: the Mac tests only a Mac runs, with one end-to-end over its UDP), the release-keys job on a Mac (`darwin-keys`, gated by `keys`) and the macOS desktop job run when their code changes (`scripts/ci-changes.sh`). `pr-gate` needs every one of them. A push to main runs the rest, the lab's parts 2 and 3 included, and the full race, Windows and root suites in parts, and the lab's part 1. It starts no Mac job of `ci.yml`: the release gate reads that run, and a Mac runner that never came failed it.
- `build-main.yml`, on each push to main: the release artifacts of that commit (the Go binaries, the desktop installers and the image), which a patch release promotes instead of building (`scripts/promote-check.sh`). Its Mac job is the one Mac runner a push starts.
- `macos.yml`, by hand: the whole Go suite on a Mac (nightly.yml runs it each night).
- `nightly.yml`, each night: the whole Mac suite, the desktop app's Mac tests, the whole lab, the race, Windows and root suites, `TestE2E_Upgrade` against the last release (`HOP_E2E_OLD`), and the vet checks against new advisories. A release needs its newest run green and finished within 24 hours (`scripts/ci-passed.sh`).

## Code Quality Rules

See the **Coding Principles** section in `CLAUDE.md` for the complete list.
Key highlights:

- Never store secrets in plaintext — encrypt (AES-GCM) or hash (SHA-256)
- Always `http.MaxBytesReader` on request bodies
- Never serialize `*db.Node` or `*db.User` — use DTOs
- Tokens must be single-use, time-bounded, consumed atomically
- No shell interpolation of user input — use `exec.Command` directly
- Check `rows.Err()` after every database iteration
- Authorization through `authz.CanAccessNetwork()` — never inline checks
- All queries through `ResilientDB` wrapper (lock retry)
- SQL in `.sql` files (sqlc), not in Go code
- Rate-limit all public endpoints
- Audit security-significant actions

## Swagger API Docs

```bash
make swagger          # regenerates swagger/ from the handlers' annotations (swag v2.0.0-rc5, the version go.mod has)
make swagger-check    # regenerates and fails if swagger/ differs from the last commit; CI and make preflight run it
```

Access at: `http://localhost:9473/swagger/`. Only handlers with an `@Router` annotation are in it. The server serves `doc.json` itself (`internal/api/router.go`): http-swagger reads swag v1's registry, and `swagger/` registers with swag v2. `TestE2E_APIDocs` checks that the server serves `swagger/swagger.json` as it is, operations and models included, and names no host (with one, "Try it out" calls that host instead of the server the page came from).
