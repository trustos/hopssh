Status: approved 2026-12-29

# Devices find the direct path again after they move, and we can see why when they do not

## Outcome
A laptop that leaves home gets a connection within seconds and a direct path as soon as one
exists. The machine that stays at home keeps its own open port. When a pair stays on the relay,
the logs and the status say why.

## What was shown (2026-12-29)
| Cause | How it was tested | Result |
|---|---|---|
| An old connection keeps following a port that has moved to another machine | Lab, `TestPortMovesToTheOther`: the home router remembers a quiet connection for 30 s: direct after 26-36 s. For 120 s: still relayed after 2 min, also after 45 s of silence; direct after 150 s of silence | Proven in the lab. Live: a pause of 20 s changed nothing, one of 60 s brought the direct path (the laptop's outside port changed too, so the live test alone does not say which router forgot) |
| A refused outside port (UPnP 718): no other port is asked for | `TestUPnP_Map_PortTakenByAnother` fails | Proven |
| A lost mapping is never withdrawn, so peers get a dead address | `TestManager_LostMappingIsWithdrawn` fails; seen live | Proven |
| The router is looked up once, at start | Lab, `TestNewRouterIsAsked` fails: the second router is not asked within 2 min | Proven |
| One lost packet stops a relay from being set up, until a tunnel is renewed | Lab: no connection at all for 2 min after a move, 4 of 4. With a trial change in the server: 3 of 3 connect | Proven in the lab. Rare in production: 3 of 93 answers not passed on |

## Scope
`internal/portmap`, its use in `internal/client`, `patches/relays.patch`, `internal/api/renew.go`,
the macOS service setup.

Left out:
- Pausing the questions on a relayed path so that a router forgets. Both devices would have to be
  silent together, and every other recovery would get slower. Own ports remove the cause. A port
  that someone moves by hand can still leave a pair relayed until the router forgets.
- Changing the port the agent listens on: people have opened 4242 in firewalls.
- The nightly run that finds no Mac runner.

## Decisions
- Each device and network asks for its own outside port, always the same one, instead of 4242. Then a
  port does not pass from one machine to another. The inside port stays as it is.
- The relay fault is fixed in the server. Agents need no update for it.
- Nothing about paths, back-off or keepalives changes.

## Behaviour
1. **Relay.** When a device asks the server for a relay and the server's own request to that device
   is still unanswered, the device's request counts as the answer: the server takes its index and
   passes on the other side's answer. A repeated request leaves a relay that is up as it is (added
   2026-12-29: if the server's new request is lost, both ends think the relay is up and never ask).
2. **Outside port.** Computed from the node ID, in 20000-59999, so it survives a restart. If the
   router refuses it, try 3 more ports computed the same way, then report the failure. Renewals ask
   for the port that was granted. If the router grants a different port, that one is used. A router
   that insists on equal ports (UPnP 724) is asked for the inside port, as before.
3. **Withdrawal.** When a mapping is dropped (new network, three failed renewals, a minute apart), the change handler
   is called with the old address and an empty new one, before the next probe. The agent stops
   advertising the address. If the same address is granted again it is advertised again.
4. **Router.** Every probe finds the gateway afresh and forgets the UPnP service found earlier. A
   renewal keeps using the router that granted the mapping.
5. **Own address.** An agent does not try a peer at an address that is its own current outside mapping.
6. **Visibility.**
   - Server: a refused heartbeat or renewal is logged with the node ID (shortened, control
     characters removed), the caller's address and the reason (unknown node or wrong token), at most
     once per 10 min for each node, with a bound on how many are remembered. Never the token.
   - Agent: the reason for a refused mapping is logged at info level when it changes.
   - `hop-agent status`: the outside port, or why there is none.
   - macOS: the installer sets up log rotation (50 MB, 3 kept); uninstall removes it. An existing
     hop-agent rule is left alone.

## Parts
1. **Relay** (server). Nebula patch and a unit test with the lost request.
2. **Port mapping** (agent). Points 2-5. Depends on 1 for the lab test to connect.
3. **Visibility.** Point 6. Depends on 2 for the status.

## Done when
- The three failing unit and lab tests above pass, and the relay test connects 10 of 10.
- `TestPortMovesToTheOther` is changed to two agents that get their ports from a router that refuses a
  taken one and remembers for 120 s: direct within 60 s of the move. A variant without own ports has
  to fail first.
- Also tested: a refused port, a changed port on renewal, moving to a network without port mapping,
  coming back home, two networks on one device.
- `make test-race`, the e2e tests against the real server (refused heartbeat), and the full
  `make netlab` pass, with no silence longer than in `docs/wiki/concepts/netlab.md`.
- After a release, live: the laptop leaves home for the office and gets the home machine directly
  within a minute; its old address is gone from the server's answer.

## Rollout (each on the owner's word)
Merge, release and deploy the server (this alone ends the relay fault), then update the agents: the
machine that stays at home first, then the laptops.
