---
type: incident
title: 2026-12-29 — a laptop that left home stayed on the relay for more than an hour
status: fixed on fix/port-moves-between-devices (not yet on main)
last_compiled: 2026-12-29
sources:
  - docs/specs/direct-paths-and-port-mapping.md
  - internal/portmap/portmap.go
  - internal/client/instance.go
  - patches/relays.patch
  - internal/netlab/portmove_linux_test.go
---

# 2026-12-29 — relayed after leaving home

## What happened

A laptop went from home to an office. The machine that stayed at home was reachable only over the relay
until the laptop's hopssh was off for a minute. The logs did not say why.

## Causes

Each was reproduced before anything was changed. The lab results are in [[concepts/netlab]].

1. **One outside port for every device.** Every agent asked its router for 4242. The laptop held the port at
   home, so the other machine was refused (UPnP 718) and asked for no other. When the laptop left, the lease
   ran on for up to 2 h.
2. **A router keeps an old flow on its old target.** Once the port had passed to the machine at home, new
   flows reached it, but the flow the laptop's agent already had kept going to the laptop's old address in the
   house. The agent's own questions, one about every 20 s, kept that entry alive. A router that remembers for
   120 s never let go; after 150 s of silence the pair was direct.
3. **A lost mapping was never withdrawn,** so peers were given an address that led nowhere, and the router
   was looked up once, at the start: a new network's router was never asked.
4. **A relay could stay half set up.** When the server's request for a relay is lost, both sides wait: the
   device asks the server itself, and the server does not take that as the answer. No connection at all for
   2 minutes, 10 of 10 runs. A repeated request had a second fault: it set an established relay back to
   "requested". Nebula v1.12.0 has both (read in its source, 2026-12-29). In production it is rare: 3 of 93
   answers were not passed on.

## Fix

- Each device and network has outside ports of its own, computed from the node ID: a port no longer passes
  from one machine to another. Four are tried.
- A mapping that is lost is withdrawn, also from what the server tells the others. After a change of network
  the new router is asked.
- A failed renewal is repeated after a minute, not after half a lease. Before, the address of a router that
  had restarted was given out for an hour or more. PCP keeps one nonce for each process: with a new one for
  each request, a strict router refuses the renewal (RFC 6887, 11.3).
- The relay faults are fixed in `patches/relays.patch`. It runs in the server; agents need no update for it.
- `hop-agent status` shows the outside port or why there is none; the server logs a refused heartbeat.

## Left

- A port that someone moves by hand can still leave a pair relayed until the router forgets the old flow.
- An agent's own address that arrives through Nebula's lighthouse answers (not the heartbeat) is not filtered
  out. It costs a few packets.

## Lesson

A path that is only bad for flows that already exist looks healthy to every new probe. Test with the agent's
own flow, or from its port.
