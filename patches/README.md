# Vendor patches: Nebula and gVisor

Applied on top of `slackhq/nebula` **v1.11.2**, and of `gvisor.dev/gvisor` **v0.0.0-20240423190808-9d7a357edefe** (the TCP/IP stack of Nebula's userspace service, at the version Nebula brings), by `make patch-vendor` (or `make vendor`, which vendors first).

- Each patch is one theme. Each applies alone to the pristine tree, and all of them apply in order and in reverse with the same result, but they do not all compile without the others: see "Needs" below. A file may be in two patches when their hunks and the lines around them are apart. `make patch-check` shows the first part: against a pristine tree from the module cache (offline), each patch applies alone, all apply in order and in reverse order with no fuzz and give the same files, and `vendor/` is what they make; then the packages they touch build with their tests for darwin, linux and windows, with all the patches. It fails on a patch that does not apply, on a hand edit in `vendor/`, and on a test of one system that the others would build (only the last part of a file's name before `_test.go` picks a system: `udp_darwin_x_test.go` needs a `//go:build darwin` line). It does not build a patch without the others.
- `make patch-vendor` stops at a patch that does not apply. Until November 2026 it carried on in silence, and one patch (the old 12) was in no build for months.
- `go mod vendor` removes them all. Always run `make patch-vendor` after it.
- `vendor/` is gitignored, except `nebula/control.go` and `nebula/overlay/tun_darwin.go`, which are tracked in their patched form.

## Inventory

"Was" is the number of the patch against v1.10.3 (see `git log` before the upgrade for those files). A patch written since has none; its number in the docs of the day is in brackets.

| File | What | Was |
|---|---|---|
| `cert-skew.patch` | `cert.ClockSkewTolerance` (1 h): a cert slightly outside its validity is accepted. Upstream `Expired()` has no tolerance. | 25 |
| `control-api.patch` | What the agent calls on `*nebula.Control`: advertise addresses from port mapping (`AddAdvertiseAddr`, `RemoveAdvertiseAddr`), peer endpoints from the control plane (`AddStaticHostMap`, `ReplaceStaticHostMap`), `SetInboundObserver`, `ProbeEndpoint`, `SendStuckFor`, the counters `ReceivedDirect` / `ReceivedRelayed` in `ControlHostInfo`, and `CABlocklist` (with `CAPool.Blocklist` and its test): what the CA pool in use refuses, since a reload that can't read the CA keeps the old pool and only logs. | 11, 20, 21, 22, 34 |
| `darwin-udp.patch` | macOS UDP: `sendmsg_x` / `recvmsg_x` batches, control packets ahead of data, a reader and a worker for inbound, the QoS class of the threads (`udp.ApplyOSThreadHints`, the one implementation, called by nebula's `listenIn` and `listenOut` too: libSystem called without cgo, from `qos_hint_darwin.go` and its `.s`; `qos_hint_darwin_test.go` reads the class back), a write outside a batch is sent at once, one refused destination does not drop the others, a send waits at most 1 s in the kernel, `SendStuckFor` says since when every send has run into that limit. Adds `udp.Flush(conn)`, which does nothing for a conn that has no batches, and `udp.SetBoundInterface(index)`: new sockets and every `Rebind` bind to that interface (`IP_BOUND_IF`, `IPV6_BOUND_IF`) instead of upstream's 0, so that Nebula's own packets leave by the physical interface while an exit node's routes send everything else into the tunnel ([exit nodes](../docs/wiki/decisions/exit-nodes.md); in this patch because it rewrites the same lines of `Rebind`). With its tests. | 04, 05, 08, 09, 10, 17, 18, 19, 24, 28 |
| `darwin-tun.patch` | macOS TUN: `ReadBatch` with `recvmsg_x` on the utun descriptor; the descriptor is close-on-exec. | 06, 32 |
| `read-loop.patch` | `listenIn` reads the TUN in batches and flushes the UDP queue after each; packet threads are locked and get the QoS hint from `udp.ApplyOSThreadHints` (its implementation is in `darwin-udp.patch`, cgo-free, for both packages); the inbound observer's slot. Needs `darwin-udp.patch` (see Needs). | 07, 19, 22 |
| `paths.patch` | Which address a peer is sent to: roaming back to an address is suppressed for 10 s instead of 2 (14), the LAN is preferred over a public address (15), a stray RecvError does not close a relayed tunnel (33), direct and relayed packets are counted (34), nobody moves to another path before an answer came back on it (35, `path_question.go`), a new tunnel stays the one in use (36). With tests. | 14, 15, 16, 33, 34, 35, 36 |
| `relays.patch` | The relay list is read under its lock (a data race); the lighthouse logs relay requests it drops. A device's own request for a relay counts as its answer to a request of ours that is still open: if that one was lost, the relay waited for it for ever and never passed on the other side's answer. The requester's entry is written before the request to the other side is sent, since the answer can be handled on another thread before the send returns. A repeated request leaves a relay that is up as it is: set back to Requested, it dropped the traffic of two ends that both took it for up, if our new request was lost. Upstream v1.12.0 has all three faults. With tests. | 26, 38 |
| `handshake-cache.patch` | The number of packets kept during a handshake is read under the manager's lock, the one they are added under (a data race in a log field; upstream v1.12.0 is the same). Under `-race` it failed any test that sent while a handshake was being answered. Test: `TestE2E_PacketsWhileHandshaking` in `internal/client`. | new |
| `rebind-count.patch` | `Interface.rebindCount` and each tunnel's copy of it, `HostInfo.lastRebindCount`, are atomic. `RebindUDPServer` wrote the first while the packet threads read it on every send, and every sender to a host read and wrote the second, with nothing between them (data races; upstream v1.12.0 is the same). The agent rebinds on every network change. Under `-race` it failed whatever test was sending when the network of the machine changed: the release gate of 2026-11-29. `control-api.patch` gave up one line of context for it, so that either can be dropped. | (2026-11-29) |
| `firewall-swap.patch` | The interface's firewall is an `atomic.Pointer`: a reload of the firewall section swapped it with a plain write while the packet threads read it (a data race; upstream v1.12.0 is the same). `Control.CheckFirewall(text)` builds the firewall a config would install without installing it, and `Control.FirewallRuleHash()` is the hash of the one running: a reload reports nothing, and a rule Nebula refuses is only logged. For the rules from the control plane (phase 2 of [firewall rules](../docs/wiki/concepts/firewall-rules.md)). With tests. | new |
| `service-netstack.patch` | Closing a userspace `Service` closes its netstack. Without it every close leaks a goroutine per CPU and over 1 MB. | 29 |
| `linux-udp-close.patch` | `Close` waits until the reader has left the kernel. Upstream v1.11.2 wakes it and returns, and the port stays taken for a moment. Upstream waits from v1.12.0. | 31 (UDP half) |
| `linux-tun.patch` | The same for the TUN device (`tunWaiters`); `/dev/net/tun` is opened close-on-exec, so programs started from the web terminal don't inherit it. | 31 (TUN half), 32 |
| `service-udp-send.patch` | The userspace `Service` releases each packet it has read from the netstack. Without it a UDP socket of the service took about 340 kB (343 datagrams of 1000 bytes in the test) and then no more: every later write waited for ever (upstream v1.11.2; nothing in the product sends UDP this way yet). | (2026-11-29) |
| `windows-rio-close.patch` | Windows UDP (RIO): `Close` wakes a `WriteTo` or `receive` that waits for a completion and then waits until each has left (an `RWMutex`, as wireguard-go's `bind_windows.go` does) before it frees the socket and the rings; a `WriteTo` checks `isOpen` again once it has the ring, and a `receive` before it goes round again for an oversized datagram (as wireguard-go does: `Close` now waits for that loop). Upstream checks `isOpen` once on the way in, so a `Close` during a send freed the ring under it: a nil pointer in `WriteTo` (CI, 2026-12-08, a lighthouse answering as its network closed), or `cq is corrupt` in `ListenOut`. Upstream v1.12.0 and master are the same. With tests. | (2026-12-08) |
| `gvisor-time-wait.patch` | gVisor TCP: a SYN (not a SYN+ACK) that may reopen a connection in TIME_WAIT goes to the stack's forwarder when no socket listens (`Stack.TransportProtocolHandler`). The forwarder accepts it, or Nebula's service answers with RST where nothing listens on that port any more. Upstream reopens only for a listening socket and otherwise drops the SYN and every retry until the TIME_WAIT ends, 60 s later; Nebula's userspace service accepts only through a forwarder. A new connection that met one of the node's TIME_WAITs hung, one in a few hundred. Left as upstream: a second copy of that SYN already queued behind it (the stack about a second behind) gets an RST, as every SYN queued at a closing endpoint does when no listening socket is there. | new (39) |

## Needs

Found by building with one patch left out (`go build -overlay` over a pristine tree with the other patches, for linux, darwin and windows, non-test code of `github.com/slackhq/nebula/...` and gVisor's `tcpip/stack` and `tcpip/transport/tcp`). Left out, these fail to compile:

| Left out | Fails in | Because of |
|---|---|---|
| `darwin-udp.patch` | `read-loop.patch`, `paths.patch` | `udp.Flush` (`handshake_manager.go`, `interface.go`) and `udp.ApplyOSThreadHints` (`interface.go`) |
| `paths.patch` | `control-api.patch` | `HostInfo.inDirect` (`control.go`) |
| `read-loop.patch` | `control-api.patch` | `Interface.inboundObserver` (`control.go`) |

Every other patch can be left out alone. The agent also uses `cert-skew`, `control-api` and `firewall-swap` (`internal/client` calls their API): left out, the agent does not build. That is the product's use of them, not a need between patches. The list was checked on 2026-12-15; update it when a patch gains a need.

## Dropped in the upgrade to v1.11.2

| Was | Why |
|---|---|
| 01, 27 | Upstream no longer calls `os.Exit` from a read loop: `Control.Stop()` has states and the loops end on a closed interface (PR #1661). `TestReapIdleInstances` passes 40 of 40 without them. |
| 02 | Upstream fixed the test-reply panic. |
| 03 | Upstream's macOS TUN reads without the per-packet allocation. |
| 12, 13 | The pipelined `listenIn`. It never applied, so it was in no build, and the batch read of patch 07 is what was measured. |
| 30 | The global it protected is gone. |
| 37 | `HostInfo.GetRemote()` / `SetRemote()` are atomic upstream. |

## What to run after touching them

```bash
make vendor && make patch-check && go build -mod=vendor ./... && go vet -mod=vendor ./...
```

```bash
go test -mod=vendor -race github.com/slackhq/nebula github.com/slackhq/nebula/udp ./internal/client ./internal/mesh
```

- **Linux** (the close patches run only there): the close tests and the kernel-TUN test as root, see `docs/wiki/concepts/e2e-tests.md`. On a Mac they pass whatever the Linux code does.
- **Windows** (`windows-rio-close.patch`): `go test -mod=vendor github.com/slackhq/nebula/udp` on Windows; the CI job `windows` runs it in each part (`TestCIRunsEveryKindOfTest` checks that it stays). `TestRIOCloseWaitsForUsers` stops a send or a receive at a known point (it holds a ring's lock, or waits until the goroutine's stack shows it in `GetQueuedCompletionStatus`) while `Close` runs; each of eight planted faults, one per part of the patch, fails it 3 runs of 3 (`docs/wiki/log.md`, 2026-12-08). `TestRIOCloseWhileSending` closes during sends 300 times; on upstream's code it failed 3 runs of 3, by round 17 to 128, and it caught only two of those faults. On a CI runner (`CI` set) a socket that can't be made fails the test instead of skipping it. On a Mac or Linux they are not compiled. To run them from a Mac in a Windows VM: `GOOS=windows GOARCH=arm64 go test -c -mod=vendor -o udp.test.exe github.com/slackhq/nebula/udp`.
- **Paths** (`paths.patch`, `control-api.patch`): `make netlab`, see `docs/wiki/concepts/netlab.md`.
- **gVisor** (`gvisor-time-wait.patch`): `TestTimeWaitReopen` (`./internal/client`, two bare gVisor stacks, the same port twice) is in the race run above and fails every time without the patch. Then `go test -mod=vendor -run TestE2E_ConnectAgainAfterTimeWait -count 3 ./internal/client` and `go test -mod=vendor -run TestE2E_ProxyBackToBack -count 3 ./internal/api`, through real Nebula, without `-race`: under `-race` a connection through Nebula takes about 0.5 s, and both skip themselves there.
- **Relay setup** (`relays.patch`): `relay_lost_request_test.go` (in the race run above). Without the change `TestRelayAskCountsAsAnswer` (the lost request), `TestRelayAnswerDuringSend` (the order) and `TestRelayRepeatedRequestLost` (a relay that is up) fail every time.
- **Rebind count** (`rebind-count.patch`): `TestE2E_RebindWhileSending` (`./internal/client`, in the race run above); without the patch it reports the race every time.
- **Userspace service** (`service-udp-send.patch`): `TestE2E_UDPKeepsSending` (`./internal/client`, in the race run above); without the patch it fails at about datagram 343.
- **Firewall** (`firewall-swap.patch`): `TestFirewallSwapIsSafeToRead` (in the race run above) reloads the firewall 200 times while another goroutine reads it; without the patch it fails every time under `-race` (5 of 5, 2026-11-27), and passes without `-race`. `TestCheckFirewall` shows that a reload keeps a refused rule's old firewall without a word.
- **Deleted devices** (`control-api.patch`, `CABlocklist`): `go test -mod=vendor github.com/slackhq/nebula/cert` (`TestCAPoolBlocklist`), and `TestE2E_Blocklist` (`./internal/client`, about 100 s): its step with the CA unreadable checks the pool, not the text, see `docs/wiki/concepts/deleted-devices.md`.
- **macOS speed** (`darwin-*.patch`, `read-loop.patch`): `scripts/perf_compare.sh` on two Macs against the last baseline in `results/`.
- **Upstream's own end-to-end tests** on the patched tree (in a checkout of Nebula with the patches applied): `go test -tags e2e_testing ./e2e`, without `-race`. With `-race` they fail on untouched v1.11.2 too. `TestUncleanShutdownRaceLoser` does not end with `paths.patch`: it waits for a dead tunnel to go away, and the extra packet of "ask before moving" has removed it before the test starts to wait. Skip it with `-skip`.

## Next upgrade

Upstream is at v1.12.0 (needs Go 1.27.3). There `linux-udp-close.patch` can go; `windows-rio-close.patch` stays (upstream's master was the same on 2026-12-08); check `linux-tun.patch` against upstream's close with the kernel-TUN test before dropping its waiting half.

gVisor comes with Nebula, so it changes when Nebula does. On 2026-11-27 `handleTimeWaitSegments` was the same on gVisor's `go` branch, and Nebula's master still accepted through a forwarder, so `gvisor-time-wait.patch` stays: drop it only once its three tests pass without it.
