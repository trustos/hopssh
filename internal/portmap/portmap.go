package portmap

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

// Client is implemented by each router-mapping protocol (NAT-PMP, PCP,
// UPnP). The coordinator probes all available clients in parallel and
// keeps the first one that successfully returns a mapping.
type Client interface {
	// Map requests a mapping of externalPort to internalPort from the
	// router. Returns the public AddrPort the router assigned, whose port may
	// be another one, the mapping lifetime (for refresh scheduling), or an
	// error: errPortRefused if another externalPort may be granted. A nil
	// error with zero ttl means the router didn't report a lifetime — caller
	// should pick a safe default.
	Map(ctx context.Context, internalPort, externalPort uint16) (public netip.AddrPort, ttl time.Duration, err error)

	// Unmap removes a previously-requested mapping; externalPort is the
	// granted one. Best-effort; routers
	// will eventually drop it by lifetime expiration anyway. Called on
	// graceful shutdown.
	Unmap(ctx context.Context, internalPort, externalPort uint16) error

	// Name identifies the protocol for logs and metrics ("natpmp", "pcp",
	// "upnp"). Must be stable across process lifetime.
	Name() string
}

// errPortRefused is the router's refusal of one outside port, usually because
// another machine has it. Another port may be granted.
var errPortRefused = errors.New("the outside port is refused")

// OutsidePorts are the outside ports a device asks for in one network, in this
// order: always the same ones, so that a port does not pass from one machine to
// another. nodeID is the device's ID in that network.
func OutsidePorts(nodeID string) []uint16 {
	const first, count = 20000, 40000
	var ports []uint16
	for i := 0; len(ports) < 4; i++ {
		sum := sha256.Sum256(fmt.Appendf(nil, "hopssh outside port %d %s", i, nodeID))
		p := uint16(first + binary.BigEndian.Uint32(sum[:])%count)
		if !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	return ports
}

// mapFirst asks for each of the ports until one is not refused. Any other
// error ends it: another port would not help.
func mapFirst(ctx context.Context, c Client, internalPort uint16, ports []uint16) (netip.AddrPort, time.Duration, error) {
	var err error
	for _, p := range ports {
		var addr netip.AddrPort
		var ttl time.Duration
		if addr, ttl, err = c.Map(ctx, internalPort, p); err == nil {
			return addr, ttl, nil
		}
		if !errors.Is(err, errPortRefused) {
			if p != ports[0] { // it has refused the ones before
				err = answered(err)
			}
			return netip.AddrPort{}, 0, err
		}
	}
	return netip.AddrPort{}, 0, fmt.Errorf("every outside port of %v is refused: %w", ports, err)
}

// ChangeHandler is invoked when the public mapping address changes: with a
// zero old address when a mapping is established, with a zero new one when it
// is lost, with both when the router reassigns it on a refresh. Current already
// says the new state. Not called by Stop. Caller uses this to update the
// lighthouse's advertised-addr list.
type ChangeHandler func(old, new netip.AddrPort)

// Manager is the portmap coordinator. One instance per hop-agent; probes
// all available protocols at startup, keeps the first winner, refreshes
// the mapping before the router's TTL expires.
type Manager struct {
	l            *logrus.Logger
	internalPort uint16
	ports        []uint16 // the outside ones to ask for, in this order

	// Options — injected at construction for testability.
	probeTimeout time.Duration
	newClients   func(context.Context) []Client // called for every probe

	// retryBackoff is the sequence of sleep durations between probe
	// retries when no protocol has succeeded yet. After the sequence is
	// exhausted the last value is repeated indefinitely (ceiling).
	// Exposed for tests to shrink.
	retryBackoff []time.Duration

	minRefresh time.Duration // least time between refreshes; tests shorten it

	mu      sync.Mutex
	winner  Client
	current netip.AddrPort
	ttl     time.Duration
	reason  string // why there is no mapping; empty with one, and before the first probe has ended
	onChng  ChangeHandler

	// reprobe is a buffered signal channel. External callers (the
	// network-change watcher) drop a value to request an immediate
	// re-probe — woken goroutine drains it. Buffered 1 so multiple
	// concurrent signals collapse into one probe.
	reprobe chan struct{}

	cancel context.CancelFunc
	done   chan struct{}
}

// New returns an inactive Manager that opens one of nodeID's OutsidePorts to
// internalPort. Call Start() to probe + refresh in a background goroutine.
func New(l *logrus.Logger, internalPort uint16, nodeID string) *Manager {
	if l == nil {
		l = logrus.StandardLogger()
	}
	return &Manager{
		l:            l,
		internalPort: internalPort,
		ports:        OutsidePorts(nodeID),
		// UPnP's search takes 2 s of it. The rest is for up to four refused
		// ports, each asked for twice on a router that wants permanent leases.
		probeTimeout: 8 * time.Second,
		newClients:   defaultClients,
		// Exponential-ish backoff capped at 5 min. The initial probe
		// may fail transiently (laptop just woken up, router still
		// bringing up UPnP, DHCP not finished). Subsequent retries
		// pick up once the router is actually reachable. Without this
		// an MBP observed in prod kept portmap=dead for 24 h after a
		// single startup-time failure. The short first wait is for a
		// network we just came to, whose router is not known yet.
		retryBackoff: []time.Duration{
			5 * time.Second,
			30 * time.Second,
			1 * time.Minute,
			2 * time.Minute,
			5 * time.Minute,
		},
		minRefresh: time.Minute,
		reprobe:    make(chan struct{}, 1),
	}
}

// ReProbe asks the background goroutine to drop the current mapping (if
// any) and re-run the protocol probe. Non-blocking: if a re-probe is
// already queued, the call collapses into the pending one. Safe to call
// from any goroutine. Used by the agent's network-change watcher so a
// WiFi↔cellular swap or sleep/wake cycle forces portmap to rediscover
// protocol availability and the router's external IP:port.
func (m *Manager) ReProbe() {
	select {
	case m.reprobe <- struct{}{}:
	default:
	}
}

// OnChange registers a handler that is called when the public mapping
// changes (including the initial establishment). Must be called before
// Start.
func (m *Manager) OnChange(h ChangeHandler) {
	m.onChng = h
}

// SetClients injects a custom client list (tests), used for every probe.
// Production code uses defaultClients.
func (m *Manager) SetClients(clients []Client) {
	m.newClients = func(context.Context) []Client { return clients }
}

// defaultClients are the three protocols, for the router that is the gateway
// now. NAT-PMP and PCP share UDP 5351 on the gateway and have similar latency
// characteristics; UPnP discovers via SSDP multicast (slower but covers more
// routers) and needs no gateway. Combined coverage approaches 100% of consumer
// routers that allow ANY port-mapping protocol.
func defaultClients(ctx context.Context) []Client {
	gw, err := DiscoverGateway(ctx)
	if err != nil {
		return []Client{NewUPnP(), noGateway{err}}
	}
	return []Client{NewUPnP(), NewNATPMP(gw), NewPCP(gw)}
}

// noGateway stands in for the protocols that need a gateway when there is
// none, so that the probe hears why.
type noGateway struct{ err error }

func (noGateway) Name() string { return "gateway" }

func (c noGateway) Map(context.Context, uint16, uint16) (netip.AddrPort, time.Duration, error) {
	return netip.AddrPort{}, 0, because(whyNoGateway, c.err)
}

func (noGateway) Unmap(context.Context, uint16, uint16) error { return nil }

// Current returns the most recent successful public mapping. Zero-value
// AddrPort if no mapping has been established yet.
func (m *Manager) Current() netip.AddrPort {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

// Status returns the outside address or, without one, the reason in plain
// words. Both are empty while the first probe is running, and while the next
// one is after a mapping was lost.
func (m *Manager) Status() (outside netip.AddrPort, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current, m.reason
}

// LifetimeSeconds returns the router-reported lease lifetime of the current
// mapping, in seconds. 0 if no mapping is established or if the protocol
// didn't include a lifetime hint (some routers lie). Callers use this to
// tag the endpoint with an expiry timestamp when distributing it via the
// control plane (Layer 1 — RFC 6886-aligned TTL propagation), so other
// peers can prune stale entries proactively when the lease elapses.
//
// Reflects the most-recent successful probe; rotates with each refresh.
func (m *Manager) LifetimeSeconds() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ttl <= 0 {
		return 0
	}
	return int(m.ttl.Seconds())
}

// Start probes for a port mapping in the background. Returns nil once
// the background goroutine is running; the actual mapping may or may
// not be established by the time Start returns. Callers use OnChange to
// be notified when a mapping lands (or Current() to poll).
//
// If no protocol succeeds within probeTimeout, the Manager logs the reason, if
// it is a new one, and tries again later. Subsequent Start calls return an error.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.cancel != nil {
		m.mu.Unlock()
		return errors.New("portmap: Start already called")
	}

	runCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	m.done = make(chan struct{})
	m.mu.Unlock()

	go m.run(runCtx)
	return nil
}

// Stop cancels the background goroutine and attempts a best-effort unmap.
// Safe to call multiple times; subsequent calls are no-ops.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.cancel = nil
	m.mu.Unlock()

	if cancel == nil {
		return
	}
	cancel()
	<-done

	m.mu.Lock()
	winner, port := m.winner, m.current.Port()
	m.mu.Unlock()
	if winner != nil {
		ctx, c := context.WithTimeout(context.Background(), 2*time.Second)
		defer c()
		if err := winner.Unmap(ctx, m.internalPort, port); err != nil {
			m.logError(err).WithField("protocol", winner.Name()).Debug("portmap: unmap on stop")
		}
	}
}

func (m *Manager) run(ctx context.Context) {
	defer close(m.done)

	failed := 0 // probes since the last success or re-probe request
	for {
		winner, addr, ttl, err := m.probe(ctx)
		if winner != nil {
			failed = 0
			m.onProbeSuccess(winner, addr, ttl)
			// refreshLoop returns when ctx is cancelled OR a re-probe
			// signal is observed OR the mapping is lost.
			if m.refreshLoop(ctx, winner); ctx.Err() != nil {
				return // Stop unmaps
			}
			m.withdraw()
			continue
		}

		// No protocol succeeded this round. Sleep a backoff and retry.
		// Previously (pre-v0.10.11) the goroutine parked on <-ctx.Done()
		// here forever — one transient probe failure at startup
		// permanently silenced portmap. Retry indefinitely instead.
		if ctx.Err() != nil {
			return
		}
		m.onProbeFailure(err)
		t := time.NewTimer(m.retryAttemptDelay(failed))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
			failed++
		case <-m.reprobe: // another network: start over
			t.Stop()
			failed = 0
		}
	}
}

// onProbeSuccess records a winning probe result and invokes the change
// handler (lighthouse advertise_addr injection).
func (m *Manager) onProbeSuccess(winner Client, addr netip.AddrPort, ttl time.Duration) {
	m.mu.Lock()
	prev := m.current
	m.winner = winner
	m.current = addr
	m.ttl = ttl
	m.reason = ""
	handler := m.onChng
	m.mu.Unlock()

	m.l.WithFields(logrus.Fields{
		"protocol": winner.Name(),
		"public":   addr.String(),
		"ttl":      ttl,
	}).Info("portmap: established public mapping")

	if handler != nil {
		handler(prev, addr)
	}
}

// onProbeFailure keeps the reason of a probe that gave no mapping, and logs it
// when it is not the one of the probe before.
func (m *Manager) onProbeFailure(err error) {
	reason := whyOf(err).String()
	m.mu.Lock()
	changed := m.reason != reason
	m.reason = reason
	m.mu.Unlock()
	if changed {
		m.logError(err).Infof("portmap: no outside port: %s; falling back to hole-punching only (will retry)", reason)
	}
}

// logError is WithError for an error that may quote a router.
func (m *Manager) logError(err error) *logrus.Entry {
	return m.l.WithField(logrus.ErrorKey, CleanText(err.Error()))
}

// withdraw drops the cached winner + current mapping, then tells the handler
// that the address is gone. Whoever reads Current from now on, the handler
// too, must not see it any more.
func (m *Manager) withdraw() {
	m.mu.Lock()
	prev := m.current
	m.winner = nil
	m.current = netip.AddrPort{}
	m.ttl = 0
	handler := m.onChng
	m.mu.Unlock()

	m.l.WithField("public", prev.String()).Info("portmap: public mapping withdrawn")
	if handler != nil {
		handler(prev, netip.AddrPort{})
	}
}

// retryAttemptDelay returns the backoff for the Nth failed attempt.
// Attempts beyond len(retryBackoff)-1 all use the last (capped) value.
func (m *Manager) retryAttemptDelay(attempt int) time.Duration {
	if len(m.retryBackoff) == 0 {
		return 30 * time.Second
	}
	if attempt >= len(m.retryBackoff) {
		return m.retryBackoff[len(m.retryBackoff)-1]
	}
	return m.retryBackoff[attempt]
}

// probe returns the first client that succeeds or, when all have failed or
// probeTimeout is over, the most telling of their errors. The clients are new
// ones: they find the gateway and the UPnP service afresh.
func (m *Manager) probe(ctx context.Context) (Client, netip.AddrPort, time.Duration, error) {
	probeCtx, cancel := context.WithTimeout(ctx, m.probeTimeout)
	defer cancel()
	// At the end of probeCtx the clients give up and say what they know. Wait
	// for that, but not for one that hangs.
	late := time.NewTimer(m.probeTimeout + 500*time.Millisecond)
	defer late.Stop()

	type result struct {
		client Client
		addr   netip.AddrPort
		ttl    time.Duration
		err    error
	}
	clients := m.newClients(probeCtx)
	ch := make(chan result, len(clients))
	for _, c := range clients {
		go func(c Client) {
			addr, ttl, err := mapFirst(probeCtx, c, m.internalPort, m.ports)
			ch <- result{c, addr, ttl, err}
		}(c)
	}

	failure := errors.New("no answer")
	for range clients {
		select {
		case r := <-ch:
			if r.err == nil {
				return r.client, r.addr, r.ttl, nil
			}
			m.logError(r.err).WithField("protocol", r.client.Name()).Debug("portmap: probe failed")
			if whyOf(r.err) > whyOf(failure) {
				failure = r.err
			}
		case <-ctx.Done():
			return nil, netip.AddrPort{}, 0, ctx.Err()
		case <-late.C:
			return nil, netip.AddrPort{}, 0, failure
		}
	}
	return nil, netip.AddrPort{}, 0, failure
}

// refreshLoop keeps the mapping alive, on the router and the outside port that
// were granted. Returns when ctx is cancelled, a re-probe was requested OR
// refresh has failed for too long — in the last two cases the caller should
// drop the current winner and re-run probe().
func (m *Manager) refreshLoop(ctx context.Context, winner Client) {
	const refreshFailureLimit = 3
	refreshFailures := 0

	for {
		m.mu.Lock()
		ttl, port := m.ttl, m.current.Port()
		m.mu.Unlock()

		// Refresh at 50% of ttl, floor at 60 s so a misbehaving router
		// returning ttl=0 or very small can't create a tight busy-loop.
		// After a failure as soon as that: a router that restarted has
		// forgotten the port, and peers are still sent to it.
		sleep := ttl / 2
		if sleep < m.minRefresh || refreshFailures > 0 {
			sleep = m.minRefresh
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(sleep):
		case <-m.reprobe:
			m.l.Info("portmap: re-probe requested, dropping current mapping")
			return
		}

		rctx, rcancel := context.WithTimeout(ctx, m.probeTimeout)
		addr, newTTL, err := winner.Map(rctx, m.internalPort, port)
		rcancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			refreshFailures++
			m.logError(err).
				WithField("protocol", winner.Name()).
				WithField("consecutive_failures", refreshFailures).
				Warn("portmap: refresh failed; holding last mapping")
			if refreshFailures >= refreshFailureLimit {
				m.l.WithField("protocol", winner.Name()).
					Info("portmap: refresh failed repeatedly, re-probing from scratch")
				return
			}
			continue
		}
		refreshFailures = 0

		m.mu.Lock()
		prev := m.current
		changed := prev != addr
		m.current = addr
		m.ttl = newTTL
		handler := m.onChng
		m.mu.Unlock()

		if changed {
			m.l.WithFields(logrus.Fields{
				"protocol": winner.Name(),
				"was":      prev.String(),
				"now":      addr.String(),
			}).Info("portmap: external address changed on refresh")
			if handler != nil {
				handler(prev, addr)
			}
		}
	}
}
