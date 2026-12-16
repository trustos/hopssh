package client

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A new choice of an exit is tried before it stands. The tunnel can work
// while no name resolves: when macOS asks Tailscale first, and not the exit
// (exitDNSEntry), Tailscale can't reach its own resolvers. Names that are
// cached hide it for minutes, then the internet looks dead (2026-12-15).
//
// Only a new choice is tried. One that stood before a restart or a network
// change keeps its traffic off the device's own line whatever happens:
// turning it off by itself then would leak it.

// errExitUndone: the exit chosen is not in use, and the device is as it was
// without one.
var errExitUndone = errors.New("the exit node was not turned on")

// exitDNSOwner and exitDNSWorks are the system's part (exit_<os>.go);
// variables for tests.
var (
	exitDNSOwner = exitForeignDNS
	exitDNSWorks = exitCheckDNS
)

// exitTrial is whether the choice in exit.json was made while this instance
// ran and was not tried yet. It is not kept on disk, and not told from SetAt:
// the server sets that back to its own clock for a device whose clock is
// ahead, which would make a choice that stood look new.
type exitTrial struct {
	run sync.Mutex // held over a trial: one at a time

	mu     sync.Mutex
	gen    uint64 // of the choice
	due    bool
	undone error // why the last one was turned off again
}

// chosen notes a new choice: via, "" for none.
func (t *exitTrial) chosen(via string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gen++
	t.due = via != ""
	t.undone = nil
}

func (t *exitTrial) state() (gen uint64, due bool, undone error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.gen, t.due, t.undone
}

// done ends the trial of choice gen.
func (t *exitTrial) done(gen uint64, undone error, due bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.gen == gen {
		t.due, t.undone = due, undone
	}
}

// tryExit tries the exit chosen on inst if it is new and in effect; when
// names don't resolve it takes the choice back, and exitTrial.undone says
// why. It blocks for some seconds and takes startMu to undo: the caller must
// not hold it. While the exit is not in effect yet (a start in progress) the
// trial stays due; the start and the heartbeats come back to it.
func tryExit(inst *meshInstance) {
	t := &inst.exitTrial
	if _, due, _ := t.state(); !due {
		return
	}
	t.run.Lock()
	defer t.run.Unlock()
	gen, due, _ := t.state()
	if !due {
		return
	}
	dir := inst.dir()
	c := loadExitChoice(dir)
	if c.Via == "" || c.State != "ready" {
		// Blocked on purpose. Once it blocked it is never undone: the traffic
		// would leave by the device's own line.
		t.done(gen, nil, false)
		return
	}
	svc := inst.liveSvc()
	inst.exitRt.mu.Lock()
	applied := inst.exitRt.dns.IsValid()
	inst.exitRt.mu.Unlock()
	if !applied {
		return
	}
	ctx := inst.lifetimeCtx()
	why := exitDNSOwner()
	if why == nil {
		why = exitDNSWorks(ctx)
	}
	if why == nil {
		t.done(gen, nil, false)
		return
	}

	inst.startMu.Lock()
	now, _, _ := t.state()
	cur := loadExitChoice(dir)
	if now != gen || cur.Via != c.Via || ctx.Err() != nil || inst.liveSvc() != svc {
		// Another choice since, or the network closed or started anew: no
		// answer then says nothing about the exit.
		inst.startMu.Unlock()
		return
	}
	// Later than the choice by the server's clock too, so that it stands.
	at := max(time.Now().UnixMilli(), cur.SetAt+1)
	if err := saveExitChoice(dir, exitChoice{Offer: cur.Offer, SetAt: at}); err != nil {
		inst.startMu.Unlock()
		log.Printf("[exit %s] save: %v", inst.name(), err)
		t.done(gen, fmt.Errorf("%w, and turning the exit node off failed: %w", why, errSwitchNotSaved), true)
		return
	}
	err := reconcileExit(inst)
	inst.startMu.Unlock()
	if err != nil && !errors.Is(err, errNotLive) {
		why = fmt.Errorf("%w; taking it down again: %w", why, err)
	} else {
		why = fmt.Errorf("%w. This device uses its own internet connection now", why)
	}
	why = fmt.Errorf("%w: %w", errExitUndone, why)
	log.Printf("[exit %s] %v", inst.name(), why)
	t.done(gen, why, false)
	inst.signalHeartbeat()
}

// tryChosen is tryExit for the one who made choice gen here and waits for the
// answer: nil when it stands.
func tryChosen(inst *meshInstance, gen uint64) error {
	tryExit(inst)
	now, _, undone := inst.exitTrial.state()
	if now != gen {
		return errors.New("another choice of exit node came in meanwhile")
	}
	if errors.Is(undone, errExitUndone) {
		inst.exitTrial.done(gen, nil, false) // the caller shows it, the status need not
	}
	return undone
}

// dnsResolver is one entry of `scutil --dns`.
type dnsResolver struct {
	Domain  string
	Servers []string
	Index   int    // of its interface, 0 when not named
	Iface   string // "utun3"
	Order   int    // macOS asks the lowest first
}

// darwinDefaultOrder is the order of the resolver of the network itself;
// scutil shows none for it when it is alone.
const darwinDefaultOrder = 200000

// parsePrimaryResolver finds the resolver macOS asks for a name no other
// entry claims: the one with no domain and the lowest order. scutil does not
// list them by it. ok is false when there is none.
func parsePrimaryResolver(out string) (r dnsResolver, ok bool) {
	// The second part lists the resolvers of single interfaces, for sockets
	// bound to one.
	out, _, _ = strings.Cut(out, "DNS configuration (for scoped queries)")
	for _, block := range strings.Split(out, "resolver #")[1:] {
		b := dnsResolver{Order: darwinDefaultOrder}
		for _, l := range strings.Split(block, "\n") {
			k, v, found := strings.Cut(l, ":")
			if !found {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch {
			case k == "domain":
				b.Domain = v
			case strings.HasPrefix(k, "nameserver["):
				b.Servers = append(b.Servers, v)
			case k == "if_index":
				n, name, _ := strings.Cut(v, " ")
				b.Index, _ = strconv.Atoi(n)
				b.Iface = strings.Trim(name, "()")
			case k == "order":
				if n, err := strconv.Atoi(v); err == nil {
					b.Order = n
				}
			}
		}
		if b.Domain == "" && len(b.Servers) > 0 && (!ok || b.Order < r.Order) {
			r, ok = b, true
		}
	}
	return r, ok
}

// foreignDNS says why an exit can't be used with the primary resolver r when
// the default route goes by the interface defIdx: a tunnel other than it
// answers the device's DNS. Nil when r is the physical network's, or the
// exit's own (set on the services of the physical network).
func foreignDNS(r dnsResolver, defIdx int) error {
	if r.Index == 0 || r.Index == defIdx || !tunnelIface(r.Iface) {
		return nil
	}
	who := "Another VPN (" + r.Iface + ")"
	for _, s := range r.Servers {
		if s == "100.100.100.100" { // Tailscale's on every device
			who = "Tailscale"
		}
	}
	return fmt.Errorf("%s answers this device's DNS, and names would not resolve through the exit node. Turn off its DNS, or disconnect it, and choose the exit node again", who)
}

// exitDNSIsOurs reports whether servers are what an exit in use put on the
// system: on every network service, so on a VPN's too. inUse is whether one
// put any.
func exitDNSIsOurs(servers []string) (ours, inUse bool) {
	exitInstances.Range(func(_, v any) bool {
		inst := v.(*meshInstance)
		inst.exitRt.mu.Lock()
		via := inst.exitRt.dns
		inst.exitRt.mu.Unlock()
		if via.IsValid() {
			inUse = true
			ours = slices.Contains(servers, via.String())
		}
		return !ours
	})
	return ours, inUse
}

// tunnelIface reports whether macOS names a tunnel so: a VPN app's, the
// built-in IKEv2 and L2TP.
func tunnelIface(name string) bool {
	for _, p := range []string{"utun", "ipsec", "ppp"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// How exitCheckDNS asks; variables for tests.
var (
	exitDNSSettle = 2 * time.Second  // for the system to take the new servers
	exitDNSWindow = 15 * time.Second // for one answer
	exitDNSAsk    = 4 * time.Second  // for each question
	exitDNSRetry  = time.Second
	// Either is enough: one name's own servers may be down.
	exitDNSNames  = []string{"captive.apple.com.", "one.one.one.one."}
	exitDNSLookup = func(ctx context.Context, name string) error {
		_, err := net.DefaultResolver.LookupHost(ctx, name)
		return err
	}
)

// askSystemDNS reports whether the system's resolver, the one applications
// use, answers (Go asks it on macOS without cgo too, through libSystem; with
// GODEBUG=netdns=2 it says so). flush empties its cache, which would answer for it.
func askSystemDNS(ctx context.Context, flush func() error) error {
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
		return ctx.Err() == nil
	}
	if !wait(exitDNSSettle) {
		return ctx.Err()
	}
	if err := flush(); err != nil {
		// What is cached may hide a failure: no reason to refuse the exit.
		log.Printf("[exit] flush the DNS cache: %v", err)
	}
	end := time.Now().Add(exitDNSWindow)
	var last error
	for {
		for _, n := range exitDNSNames {
			c, cancel := context.WithTimeout(ctx, exitDNSAsk)
			err := exitDNSLookup(c, n)
			cancel()
			if err == nil {
				return nil
			}
			last = err
		}
		if time.Now().After(end) || !wait(exitDNSRetry) {
			break
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	log.Printf("[exit] no name resolves through the exit: %v", last)
	return errors.New("no name resolved through it, so this device would have had no internet")
}
