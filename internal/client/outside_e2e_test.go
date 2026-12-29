package client

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/portmap"
)

// fakeRouter gives the ports that are asked for at addr, or refuses to.
type fakeRouter struct {
	mu     sync.Mutex
	addr   netip.Addr // invalid: this network opens no ports
	closed []uint16
}

func (r *fakeRouter) set(addr netip.Addr) { r.mu.Lock(); r.addr = addr; r.mu.Unlock() }
func (r *fakeRouter) Name() string        { return "fake" }

func (r *fakeRouter) Map(_ context.Context, _, out uint16) (netip.AddrPort, time.Duration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.addr.IsValid() {
		return netip.AddrPort{}, 0, errors.New("no router")
	}
	return netip.AddrPortFrom(r.addr, out), time.Hour, nil
}

func (r *fakeRouter) Unmap(_ context.Context, _, out uint16) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = append(r.closed, out)
	return nil
}

// A device's outside address reaches the others in two ways: Nebula's
// lighthouse and the server's heartbeat. Both must learn it, unlearn it when
// the device leaves, and learn it again. And no peer is at our own address.
func TestE2E_OutsideAddress(t *testing.T) {
	m := newE2EMesh(t)
	aIP, lhIP, peer, lhPort := e2eSubnet+"6", e2eSubnet+"1", e2eSubnet+"7", freeUDPPort(t)
	m.enroll("a", aIP, freeUDPPort(t), time.Hour, nil)
	m.enroll("server", lhIP, lhPort, time.Hour, nil)
	for name, r := range map[string]*strings.Replacer{
		"a":      strings.NewReplacer("127.0.0.1:9", localUDP(lhPort), "am_lighthouse: false", "am_lighthouse: false, interval: 1"),
		"server": strings.NewReplacer(`am_lighthouse: false, hosts: ["`+lhIP+`"]`, "am_lighthouse: true"),
	} {
		file := filepath.Join(m.dir, name, "nebula.yaml")
		yaml, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(r.Replace(string(yaml))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var beats atomic.Int32
	var told atomic.Pointer[[]any]
	fn := func(body map[string]any) any {
		if body["nodeId"] == "node-a" {
			eps, _ := body["selfEndpoints"].([]any)
			told.Store(&eps)
			beats.Add(1)
		}
		return map[string]any{}
	}
	m.onHeartbeat.Store(&fn)
	if err := m.c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	within(t, 30*time.Second, "both instances", func() bool { return m.live("a") && m.live("server") })
	a, lighthouse := m.c.instances.get("a"), m.c.instances.get("server").control()

	home := netip.AddrPortFrom(netip.MustParseAddr("203.0.113.7"), portmap.OutsidePorts("node-a")[0])
	known := func(want bool) {
		t.Helper()
		before := beats.Load()
		within(t, 20*time.Second, "the heartbeat", func() bool {
			eps := told.Load()
			return eps != nil && slices.Contains(*eps, any(home.String())) == want
		})
		within(t, 20*time.Second, "the lighthouse", func() bool {
			c := (*lighthouse.QueryLighthouse(netip.MustParseAddr(aIP)))[aIP]
			return c != nil && slices.Contains(c.Reported, home) == want
		})
		time.Sleep(time.Second)
		if n := beats.Load() - before; n > 2 {
			t.Errorf("%d heartbeats for one change", n)
		}
	}
	router := &fakeRouter{addr: home.Addr()}
	pm := portmap.New(nil, 4242, a.nodeID())
	pm.SetClients([]portmap.Client{router})
	a.runPortmap(a.lifetimeCtx(), pm)
	known(true)

	router.set(netip.Addr{})
	pm.ReProbe()
	known(false)
	a.reinjectPortmapAddr() // a restart of Nebula must not bring it back
	known(false)

	// The router gave us the address that the peer had.
	reported := func() []netip.AddrPort {
		m := a.control().QueryLighthouse(netip.MustParseAddr(peer))
		if m == nil || (*m)[peer] == nil {
			return nil
		}
		return (*m)[peer].Reported
	}
	other := netip.MustParseAddrPort("203.0.113.8:30000")
	injectPeerEndpoints(a, map[string][]string{peer: {home.String()}})
	if got := reported(); !slices.Equal(got, []netip.AddrPort{home}) {
		t.Fatalf("without a mapping the peer is at %v", got)
	}

	router.set(home.Addr())
	pm.ReProbe()
	known(true)

	for _, tc := range []struct{ eps, want []netip.AddrPort }{
		{[]netip.AddrPort{home}, nil},
		{[]netip.AddrPort{home, other}, []netip.AddrPort{other}},
	} {
		var eps []string
		for _, ep := range tc.eps {
			eps = append(eps, ep.String())
		}
		for path, inject := range map[string]func(){
			"heartbeat": func() { injectPeerEndpoints(a, map[string][]string{peer: eps}) },
			"cache":     func() { injectCachedPeerEndpoints(a) }, // which the heartbeat has written
		} {
			if err := savePeerCache(a, map[string][]string{peer: eps}); err != nil {
				t.Fatal(err)
			}
			a.control().ReplaceStaticHostMap(netip.MustParseAddr(peer), []netip.AddrPort{home}) // from before
			inject()
			if got := reported(); !slices.Equal(got, tc.want) {
				t.Errorf("%s with %v: the peer is at %v, want %v", path, eps, got, tc.want)
			}
		}
	}

	if err := m.c.Disconnect(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	router.mu.Lock()
	defer router.mu.Unlock()
	if !slices.Equal(router.closed, []uint16{home.Port()}) {
		t.Errorf("closed the ports %v, want %d", router.closed, home.Port())
	}
}

// Nebula may be gone or not there yet when the mapping changes.
func TestMappingChanged_WithoutNebula(t *testing.T) {
	inst := newMeshInstance(&Enrollment{Name: "home", NodeID: "node-a", ListenPort: 4242})
	inst.close()
	inst.mappingChanged(netip.AddrPort{}, netip.MustParseAddrPort("203.0.113.7:30000"))
	inst.mappingChanged(netip.MustParseAddrPort("203.0.113.7:30000"), netip.AddrPort{})
	if len(inst.heartbeatTrigger) != 1 {
		t.Error("the heartbeat was not asked for once")
	}
}
