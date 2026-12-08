package client

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/slackhq/nebula"
)

// fakeReach is the part of Nebula's control the reach loop uses.
type fakeReach struct {
	hosts  []nebula.ControlHostInfo
	asked  []netip.Addr // ProbeEndpoint
	shaken []netip.Addr // CreateTunnel
}

func (f *fakeReach) ListHostmapHosts(bool) []nebula.ControlHostInfo { return f.hosts }
func (f *fakeReach) ProbeEndpoint(a netip.Addr, _ netip.AddrPort) bool {
	f.asked = append(f.asked, a)
	return true
}
func (f *fakeReach) CreateTunnel(a netip.Addr) { f.shaken = append(f.shaken, a) }

var (
	reachLH  = netip.MustParseAddr("10.42.1.1")
	reachNas = netip.MustParseAddr("10.42.1.3")
	reachTV  = netip.MustParseAddr("10.42.1.4")
	reachPC  = netip.MustParseAddr("10.42.1.5")
)

// host is a tunnel to addr: direct unless relayed, with heard packets received.
func host(addr netip.Addr, index uint32, heard uint64, relayed bool) nebula.ControlHostInfo {
	h := nebula.ControlHostInfo{VpnAddrs: []netip.Addr{addr}, LocalIndex: index}
	if relayed {
		h.ReceivedRelayed = heard
		h.CurrentRelaysToMe = []netip.Addr{reachLH}
	} else {
		h.ReceivedDirect = heard
		h.CurrentRemote = netip.MustParseAddrPort("203.0.113.9:4242")
	}
	return h
}

func newTestReach(t0 time.Time) (*reachWatch, *[]string) {
	var lines []string
	w := newReachWatch("home", map[netip.Addr]struct{}{reachLH: {}}, t0)
	w.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	return w, &lines
}

// run ticks every reachTick from t0 for d, changing nothing.
func run(w *reachWatch, f *fakeReach, t0 time.Time, d time.Duration, online map[netip.Addr]reachPeer) (time.Time, reachSnapshot) {
	var s reachSnapshot
	t := t0
	for ; t.Sub(t0) <= d; t = t.Add(reachTick) {
		s = w.tick(f, t, online)
	}
	return t, s
}

func TestReach_LighthouseHeardIsReached(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, lines := newTestReach(t0)
	f := &fakeReach{hosts: []nebula.ControlHostInfo{host(reachLH, 7, 1, false)}}
	s := w.tick(f, t0, nil)
	if s.Lighthouse != reachReached {
		t.Fatalf("lighthouse heard at once: state %q, want %q", s.Lighthouse, reachReached)
	}
	// It keeps answering: no question is needed.
	for i := 1; i <= 30; i++ {
		f.hosts[0].ReceivedDirect++
		s = w.tick(f, t0.Add(time.Duration(i)*reachTick), nil)
	}
	if s.Lighthouse != reachReached || len(f.asked) != 0 {
		t.Fatalf("lighthouse that keeps answering: state %q, asked %d times; want reached, never asked", s.Lighthouse, len(f.asked))
	}
	if len(*lines) != 1 || !strings.Contains((*lines)[0], "reaches the lighthouse") {
		t.Fatalf("want one log line for the change to reached, got %q", *lines)
	}
}

func TestReach_QuietLighthouseIsAskedThenLost(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, lines := newTestReach(t0)
	f := &fakeReach{hosts: []nebula.ControlHostInfo{host(reachLH, 7, 1, false)}}
	w.tick(f, t0, nil)

	// Quiet for less than reachAskAfter: not asked yet.
	_, s := run(w, f, t0.Add(reachTick), reachAskAfter-2*reachTick, nil)
	if len(f.asked) != 0 {
		t.Fatalf("asked after %s of quiet, want after %s", reachAskAfter-reachTick, reachAskAfter)
	}
	// Quiet past reachAskAfter: asked, once per reachAskAfter, and still reached.
	_, s = run(w, f, t0.Add(reachAskAfter), reachLostAfter-reachAskAfter-2*reachTick, nil)
	if len(f.asked) == 0 || f.asked[0] != reachLH {
		t.Fatalf("lighthouse quiet for %s was not asked (asked %v)", reachAskAfter, f.asked)
	}
	if n := len(f.asked); n > int((reachLostAfter-reachAskAfter)/reachAskAfter)+1 {
		t.Fatalf("asked %d times in %s, want once per %s", n, reachLostAfter-reachAskAfter, reachAskAfter)
	}
	if s.Lighthouse != reachReached {
		t.Fatalf("quiet for less than %s: state %q, want reached", reachLostAfter, s.Lighthouse)
	}
	// Nothing back for reachLostAfter: unreachable, said once.
	_, s = run(w, f, t0.Add(reachLostAfter), 10*reachTick, nil)
	if s.Lighthouse != reachUnreachable {
		t.Fatalf("nothing heard for %s: state %q, want %q", reachLostAfter, s.Lighthouse, reachUnreachable)
	}
	if !s.LastHeard.Equal(t0) || !s.Since.Equal(t0.Add(reachLostAfter)) {
		t.Fatalf("last heard %v since %v, want %v and %v", s.LastHeard, s.Since, t0, t0.Add(reachLostAfter))
	}
	if got := strings.Join(*lines, "\n"); strings.Count(got, "can't reach the lighthouse") != 1 {
		t.Fatalf("want the loss logged once, got:\n%s", got)
	}

	// An answer: reached again, logged once.
	f.hosts[0].ReceivedDirect++
	s = w.tick(f, t0.Add(reachLostAfter+11*reachTick), nil)
	if s.Lighthouse != reachReached {
		t.Fatalf("answer after the loss: state %q, want reached", s.Lighthouse)
	}
	if got := strings.Join(*lines, "\n"); strings.Count(got, "reaches the lighthouse") != 2 {
		t.Fatalf("want reached logged twice (start, back), got:\n%s", got)
	}
}

func TestReach_NewTunnelToTheLighthouseCountsAsHeard(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, _ := newTestReach(t0)
	f := &fakeReach{hosts: []nebula.ControlHostInfo{host(reachLH, 7, 5, false)}}
	w.tick(f, t0, nil)
	run(w, f, t0.Add(reachTick), reachLostAfter, nil)
	// A handshake answered (new index), and nothing else received on it yet.
	f.hosts[0] = host(reachLH, 8, 0, false)
	s := w.tick(f, t0.Add(reachLostAfter+2*reachTick), nil)
	if s.Lighthouse != reachReached {
		t.Fatalf("new tunnel to the lighthouse: state %q, want reached", s.Lighthouse)
	}
}

func TestReach_ConnectingAtFirstThenUnreachable(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, lines := newTestReach(t0)
	f := &fakeReach{} // no tunnel to the lighthouse
	_, s := run(w, f, t0, reachStartGrace-reachTick, nil)
	if s.Lighthouse != reachConnecting {
		t.Fatalf("first %s with no answer: state %q, want %q", reachStartGrace, s.Lighthouse, reachConnecting)
	}
	_, s = run(w, f, t0.Add(reachStartGrace), reachTick, nil)
	if s.Lighthouse != reachUnreachable || !s.LastHeard.IsZero() {
		t.Fatalf("no answer after %s: state %q last heard %v, want unreachable, never", reachStartGrace, s.Lighthouse, s.LastHeard)
	}
	if len(f.shaken) != 0 {
		t.Fatalf("the lighthouse is Nebula's to shake hands with, the loop shook %v", f.shaken)
	}
	if got := strings.Join(*lines, "\n"); !strings.Contains(got, "can't reach the lighthouse") || !strings.Contains(got, "never") {
		t.Fatalf("want a log line that says it was never reached, got:\n%s", got)
	}
}

func TestReach_DevicesWithoutATunnelAreTriedAgainLessAndLessOften(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, lines := newTestReach(t0)
	f := &fakeReach{hosts: []nebula.ControlHostInfo{host(reachLH, 1, 1, false)}}
	online := map[netip.Addr]reachPeer{reachNas: {"nas", true}, reachTV: {"tv", true}, reachPC: {"pc", false}}

	var tries []time.Duration
	for i := 0; time.Duration(i)*reachTick <= 4*time.Minute; i++ {
		now := t0.Add(time.Duration(i) * reachTick)
		f.hosts[0].ReceivedDirect++
		before := len(f.shaken)
		w.tick(f, now, online)
		for _, a := range f.shaken[before:] {
			if a == reachNas {
				tries = append(tries, now.Sub(t0))
			}
			if a == reachLH || a == reachPC {
				t.Fatalf("tried %v: only online devices are tried, never the lighthouse", a)
			}
		}
	}
	// Each wait is twice the last. The loop ticks every reachTick, so a try
	// comes at the first tick at or after its time.
	want := []time.Duration{0, reachRetryFirst, 3 * reachRetryFirst, 7 * reachRetryFirst, 15 * reachRetryFirst}
	if len(tries) < len(want) {
		t.Fatalf("nas tried at %v, want at least %v", tries, want)
	}
	for i, d := range want {
		if tries[i] < d || tries[i] >= d+reachTick {
			t.Fatalf("nas tried at %v, want at %v (each within a tick)", tries, want)
		}
	}

	s := w.tick(f, t0.Add(4*time.Minute+reachTick), online)
	d := s.Devices[reachNas]
	if d.State != deviceUnreachable || d.Reason != reasonNeverConnected || d.Tries < 5 {
		t.Fatalf("nas never answered: %+v, want unreachable, never connected, 5+ tries", d)
	}
	if got := strings.Join(*lines, "\n"); strings.Count(got, `device "nas" (10.42.1.3): online, not reachable`) != 1 {
		t.Fatalf("want nas's state logged once, got:\n%s", got)
	}
}

func TestReach_TunnelResetsTheTriesAndIsRemembered(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, lines := newTestReach(t0)
	f := &fakeReach{hosts: []nebula.ControlHostInfo{host(reachLH, 1, 1, false)}}
	online := map[netip.Addr]reachPeer{reachNas: {"nas", true}}
	run(w, f, t0, time.Minute, online)

	// nas answers: a relayed tunnel.
	at := t0.Add(time.Minute + reachTick)
	f.hosts = append(f.hosts, host(reachNas, 9, 1, true))
	s := w.tick(f, at, online)
	if d := s.Devices[reachNas]; d.State != deviceConnected || d.Path != "relayed" || d.Tries != 0 {
		t.Fatalf("nas with a relayed tunnel: %+v, want connected, relayed, tries reset", d)
	}
	// The tunnel goes; nas is still online.
	f.hosts = f.hosts[:1]
	gone := at.Add(reachTick)
	tried := len(f.shaken)
	s = w.tick(f, gone, online)
	if len(f.shaken) != tried+1 {
		t.Fatalf("nas lost its tunnel: tried %d times at once, want 1", len(f.shaken)-tried)
	}
	if d := s.Devices[reachNas]; d.State != deviceConnecting || !d.LastConnected.Equal(at) {
		t.Fatalf("just lost: %+v, want connecting, last connected %v", d, at)
	}
	_, s = run(w, f, gone.Add(reachTick), reachDeviceGrace, online)
	if d := s.Devices[reachNas]; d.State != deviceUnreachable || d.Reason != reasonLost || !d.LastConnected.Equal(at) {
		t.Fatalf("lost for %s: %+v, want unreachable, lost, last connected %v", reachDeviceGrace, d, at)
	}
	got := strings.Join(*lines, "\n")
	for _, want := range []string{`device "nas" (10.42.1.3): connected, relayed`, `device "nas" (10.42.1.3): online, not reachable: not connected, last connected`} {
		if strings.Count(got, want) != 1 {
			t.Fatalf("want %q once in:\n%s", want, got)
		}
	}
}

func TestReach_OfflineDevicesAreNotTriedButKeepTheirLastConnection(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, lines := newTestReach(t0)
	f := &fakeReach{hosts: []nebula.ControlHostInfo{host(reachLH, 1, 1, false), host(reachPC, 3, 1, false)}}
	w.tick(f, t0, map[netip.Addr]reachPeer{reachPC: {"pc", true}})
	f.hosts = f.hosts[:1]
	_, s := run(w, f, t0.Add(reachTick), time.Minute, map[netip.Addr]reachPeer{reachPC: {"pc", false}})
	for _, a := range f.shaken {
		if a == reachPC {
			t.Fatalf("offline pc was tried")
		}
	}
	d := s.Devices[reachPC]
	if d.State != deviceOffline || !d.LastConnected.Equal(t0) {
		t.Fatalf("offline pc: %+v, want offline, last connected %v", d, t0)
	}
	if got := strings.Join(*lines, "\n"); strings.Count(got, `device "pc" (10.42.1.5): offline`) != 1 {
		t.Fatalf("want pc's going offline logged once, got:\n%s", got)
	}
}

// A live tunnel wins over the server's word: a device the server calls offline
// (its heartbeat is late) is still connected from here.
func TestReach_TunnelBeatsTheServersOffline(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, _ := newTestReach(t0)
	f := &fakeReach{hosts: []nebula.ControlHostInfo{host(reachLH, 1, 1, false), host(reachTV, 4, 1, false)}}
	s := w.tick(f, t0, map[netip.Addr]reachPeer{reachTV: {"tv", false}})
	if d := s.Devices[reachTV]; d.State != deviceConnected || d.Path != "direct" {
		t.Fatalf("tv with a tunnel but offline at the server: %+v, want connected, direct", d)
	}
}

// The snapshot is a copy: the loop changing its state never changes what a
// reader holds.
func TestReach_SnapshotIsACopy(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	w, _ := newTestReach(t0)
	f := &fakeReach{hosts: []nebula.ControlHostInfo{host(reachLH, 1, 1, false), host(reachNas, 2, 1, false)}}
	s := w.tick(f, t0, map[netip.Addr]reachPeer{reachNas: {"nas", true}})
	f.hosts = f.hosts[:1]
	w.tick(f, t0.Add(time.Minute), map[netip.Addr]reachPeer{reachNas: {"nas", true}})
	if s.Devices[reachNas].State != deviceConnected {
		t.Fatalf("an older snapshot changed under its reader: %+v", s.Devices[reachNas])
	}
}
