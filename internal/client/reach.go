package client

// Whether this device reaches its lighthouse and each other device, why not,
// and since when. One loop per network; the local API (/local/status,
// /local/peers) and the heartbeat read its last result, and every change is
// logged once, in the words the app shows.
//
// The lighthouse is reached when it answered within reachLostAfter. Traffic is
// not enough on a quiet network, so a lighthouse that has been quiet for
// reachAskAfter is asked: Nebula's own test packet, which the lighthouse's
// Nebula answers (TestE2E_LighthouseAnswers), counted by patch 34.
//
// A device that the server says is online and that has no tunnel from here is
// tried again, less and less often: so "online, not reachable" means a real
// attempt failed, not that nothing was sent.

import (
	"context"
	"fmt"
	"log"
	"maps"
	"net/netip"
	"path/filepath"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/slackhq/nebula"
)

// Variables so that a test on real Nebula can run them faster.
var (
	reachTick      = 2 * time.Second
	reachAskAfter  = 10 * time.Second
	reachLostAfter = 30 * time.Second
)

const (
	reachTickLimit = 5 * time.Second // like the path watch's
	// After the loop starts, a lighthouse not heard from yet is "connecting".
	reachStartGrace = 60 * time.Second
	// A device without a tunnel is "connecting" this long after it was first tried.
	reachDeviceGrace = 10 * time.Second
	reachRetryFirst  = 15 * time.Second
	reachRetryMax    = 5 * time.Minute
	// A snapshot older than this is not trusted: the loop is stuck.
	reachStale = 20 * time.Second
)

// The lighthouse's state.
const (
	reachConnecting  = "connecting"
	reachReached     = "reached"
	reachUnreachable = "unreachable"
)

// A device's state, and why it is not connected.
const (
	deviceConnected   = "connected"
	deviceConnecting  = "connecting"
	deviceUnreachable = "unreachable" // online at the server, no tunnel from here
	deviceOffline     = "offline"

	reasonNeverConnected = "never" // not connected since the agent started
	reasonLost           = "lost"  // was connected; see LastConnected
)

type reachControl interface {
	ListHostmapHosts(pendingMap bool) []nebula.ControlHostInfo
	ProbeEndpoint(vpnAddr netip.Addr, remote netip.AddrPort) bool
	CreateTunnel(vpnAddr netip.Addr)
}

// reachPeer is what the server last said about a device (the heartbeat's peerInfo).
type reachPeer struct {
	Name   string
	Online bool
}

type deviceReach struct {
	State         string    `json:"state"`
	Path          string    `json:"path,omitempty"`   // direct or relayed, when connected
	Reason        string    `json:"reason,omitempty"` // when unreachable
	LastConnected time.Time `json:"-"`
	Tries         int       `json:"tries,omitempty"` // since the tunnel went

	firstTry time.Time
	nextTry  time.Time
	wait     time.Duration
	logged   string // the state last logged
}

type reachSnapshot struct {
	At         time.Time
	Lighthouse string    // reachConnecting, reachReached, reachUnreachable
	Since      time.Time // of the lighthouse's state
	LastHeard  time.Time // from the lighthouse; zero if never
	Devices    map[netip.Addr]deviceReach
}

type reachWatch struct {
	name        string
	start       time.Time
	lighthouses map[netip.Addr]struct{}
	logf        func(format string, args ...any)

	lh      string
	since   time.Time
	heardAt time.Time
	askAt   time.Time
	heard   map[netip.Addr][2]uint64 // per lighthouse: tunnel index, packets received
	devices map[netip.Addr]*deviceReach
	busy    atomic.Bool
}

func newReachWatch(name string, lighthouses map[netip.Addr]struct{}, start time.Time) *reachWatch {
	return &reachWatch{
		name:        name,
		start:       start,
		lighthouses: lighthouses,
		logf:        log.Printf,
		heard:       map[netip.Addr][2]uint64{},
		devices:     map[netip.Addr]*deviceReach{},
	}
}

func runReachWatch(ctx context.Context, inst *meshInstance) {
	t := time.NewTicker(reachTick)
	defer t.Stop()
	w := newReachWatch(inst.name(), readLighthouseAddrs(filepath.Join(inst.dir(), "nebula.yaml")), time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			var ctrl reachControl
			if c := inst.control(); c != nil {
				ctrl = c
			}
			w.step(inst, ctrl, now)
		}
	}
}

// step runs one tick, as the path watch does: stamped for the watchdog, never
// two at once, bounded in time, a panic logged.
func (w *reachWatch) step(inst *meshInstance, ctrl reachControl, now time.Time) {
	if w.busy.Load() {
		return
	}
	inst.markReachActivity()
	if ctrl == nil {
		return
	}
	w.busy.Store(true)
	runWithTimeout(w.name, "reach watch", reachTickLimit, func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[reach %s] CRITICAL: panic: %v\n%s", w.name, r, debug.Stack())
			}
		}()
		s := w.tick(ctrl, now, reachPeers(inst))
		inst.reach.Store(&s)
		w.busy.Store(false)
	})
}

// reachPeers is the server's last word on the other devices.
func reachPeers(inst *meshInstance) map[netip.Addr]reachPeer {
	out := map[netip.Addr]reachPeer{}
	inst.peerInfoCache.Range(func(k, v any) bool {
		addr, err := netip.ParseAddr(k.(string))
		e, ok := v.(peerInfoEntry)
		if err != nil || !ok {
			return true
		}
		// Older servers send no status and only the devices heard from lately.
		out[addr] = reachPeer{Name: e.Name, Online: e.Status != "offline"}
		return true
	})
	return out
}

func (w *reachWatch) tick(ctrl reachControl, now time.Time, peers map[netip.Addr]reachPeer) reachSnapshot {
	tunnels := map[netip.Addr]string{}
	for _, h := range ctrl.ListHostmapHosts(false) {
		if len(h.VpnAddrs) == 0 || !h.VpnAddrs[0].IsValid() {
			continue
		}
		addr := h.VpnAddrs[0]
		if _, ok := w.lighthouses[addr]; ok {
			w.lighthouseHost(addr, h, now)
			continue
		}
		switch {
		case h.CurrentRemote.IsValid():
			tunnels[addr] = "direct"
		case len(h.CurrentRelaysToMe) > 0:
			tunnels[addr] = "relayed"
		}
	}
	w.lighthouse(ctrl, now)
	w.tryDevices(ctrl, now, peers, tunnels)
	return w.snapshot(now)
}

// lighthouseHost notes whether the lighthouse sent anything since the last
// tick. A new tunnel is an answer too: its handshake was answered.
func (w *reachWatch) lighthouseHost(addr netip.Addr, h nebula.ControlHostInfo, now time.Time) {
	got := [2]uint64{uint64(h.LocalIndex), h.ReceivedDirect + h.ReceivedRelayed}
	if was, ok := w.heard[addr]; !ok || was != got {
		if got[1] > 0 || (ok && was[0] != got[0]) {
			w.heardAt = now
		}
	}
	w.heard[addr] = got
}

func (w *reachWatch) lighthouse(ctrl reachControl, now time.Time) {
	quiet := now.Sub(w.heardAt)
	if !w.heardAt.IsZero() && quiet >= reachAskAfter && !now.Before(w.askAt) {
		for addr := range w.lighthouses {
			ctrl.ProbeEndpoint(addr, netip.AddrPort{})
		}
		w.askAt = now.Add(reachAskAfter)
	}
	state := reachUnreachable
	switch {
	case !w.heardAt.IsZero() && quiet < reachLostAfter:
		state = reachReached
	case w.heardAt.IsZero() && now.Sub(w.start) < reachStartGrace:
		state = reachConnecting
	}
	if state == w.lh {
		return
	}
	w.lh, w.since = state, now
	switch state {
	case reachReached:
		w.logf("[reach %s] reaches the lighthouse", w.name)
	case reachUnreachable:
		if w.heardAt.IsZero() {
			w.logf("[reach %s] can't reach the lighthouse: never heard from it since the start (%s ago)", w.name, now.Sub(w.start).Round(time.Second))
		} else {
			w.logf("[reach %s] can't reach the lighthouse: last heard %s (%s ago)", w.name, w.heardAt.Format(time.TimeOnly), quiet.Round(time.Second))
		}
	}
}

func (w *reachWatch) tryDevices(ctrl reachControl, now time.Time, peers map[netip.Addr]reachPeer, tunnels map[netip.Addr]string) {
	for addr := range w.devices {
		if _, known := peers[addr]; !known && tunnels[addr] == "" {
			delete(w.devices, addr) // no longer in this network
		}
	}
	addrs := maps.Clone(tunnels)
	for addr := range peers {
		if _, ok := w.lighthouses[addr]; !ok {
			addrs[addr] = tunnels[addr]
		}
	}
	for addr, path := range addrs {
		d := w.devices[addr]
		if d == nil {
			d = &deviceReach{}
			w.devices[addr] = d
		}
		p := peers[addr]
		switch {
		case path != "": // a live tunnel wins over the server's word
			d.State, d.Path, d.Reason = deviceConnected, path, ""
			d.LastConnected = now
			d.Tries, d.firstTry, d.nextTry, d.wait = 0, time.Time{}, time.Time{}, 0
		case !p.Online:
			d.State, d.Path, d.Reason = deviceOffline, "", ""
			d.Tries, d.firstTry, d.nextTry, d.wait = 0, time.Time{}, time.Time{}, 0
		default:
			if !now.Before(d.nextTry) {
				ctrl.CreateTunnel(addr)
				if d.Tries == 0 {
					d.firstTry = now
				}
				d.Tries++
				d.wait = nextRetryWait(d.wait)
				d.nextTry = now.Add(d.wait)
			}
			d.Path = ""
			d.Reason = reasonNeverConnected
			if !d.LastConnected.IsZero() {
				d.Reason = reasonLost
			}
			d.State = deviceUnreachable
			if now.Sub(d.firstTry) < reachDeviceGrace {
				d.State = deviceConnecting
			}
		}
		w.logDevice(addr, p.Name, d)
	}
}

// nextRetryWait doubles the wait between tries, from reachRetryFirst up to
// reachRetryMax.
func nextRetryWait(wait time.Duration) time.Duration {
	switch {
	case wait < reachRetryFirst:
		return reachRetryFirst
	case 2*wait > reachRetryMax:
		return reachRetryMax
	}
	return 2 * wait
}

// logDevice writes one line when a device's state (or path) changes; not
// while it is only connecting.
func (w *reachWatch) logDevice(addr netip.Addr, name string, d *deviceReach) {
	if d.State == deviceConnecting {
		return
	}
	line := d.State
	switch d.State {
	case deviceConnected:
		line = "connected, " + d.Path
	case deviceUnreachable:
		line = "online, not reachable: never connected since the start"
		if d.Reason == reasonLost {
			line = "online, not reachable: not connected, last connected " + d.LastConnected.Format(time.TimeOnly)
		}
	}
	key := d.State + d.Path + d.Reason
	if key == d.logged {
		return
	}
	d.logged = key
	who := addr.String()
	if name != "" {
		who = fmt.Sprintf("%q (%s)", name, addr)
	}
	if d.State == deviceUnreachable {
		line += fmt.Sprintf(", tried %d times", d.Tries)
	}
	w.logf("[reach %s] device %s: %s", w.name, who, line)
}

func (w *reachWatch) snapshot(now time.Time) reachSnapshot {
	s := reachSnapshot{At: now, Lighthouse: w.lh, Since: w.since, LastHeard: w.heardAt, Devices: make(map[netip.Addr]deviceReach, len(w.devices))}
	for addr, d := range w.devices {
		s.Devices[addr] = *d
	}
	return s
}

// reachNow is the loop's last result, or nil when there is none or it is stale.
func (i *meshInstance) reachNow(now time.Time) *reachSnapshot {
	s := i.reach.Load()
	if s == nil || now.Sub(s.At) > reachStale {
		return nil
	}
	return s
}
