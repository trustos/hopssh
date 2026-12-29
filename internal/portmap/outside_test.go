package portmap

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// router opens ports for the machines of one network. A port that another
// machine or another inside port has is refused.
type router struct {
	ip string

	mu    sync.Mutex
	taken map[uint16]string // outside port -> holder
	asked []uint16
	gives uint16 // if set, it grants this port whatever was asked for
	err   error  // if set, every request fails with it
}

func newRouter(ip string) *router { return &router{ip: ip, taken: map[uint16]string{}} }

func (r *router) lock(f func()) { r.mu.Lock(); defer r.mu.Unlock(); f() }

func (r *router) requests() (out []uint16) {
	r.lock(func() { out = slices.Clone(r.asked) })
	return out
}

func (r *router) holds(port uint16) (who string) {
	r.lock(func() { who = r.taken[port] })
	return who
}

// from is the client of a machine in this router's network.
func (r *router) from(host string) Client { return &routerClient{r, host} }

type routerClient struct {
	r    *router
	host string
}

func (c *routerClient) Name() string { return "router" }

func (c *routerClient) Map(_ context.Context, in, out uint16) (addr netip.AddrPort, ttl time.Duration, err error) {
	c.r.lock(func() {
		c.r.asked = append(c.r.asked, out)
		if err = c.r.err; err != nil {
			return
		}
		if c.r.gives != 0 {
			out = c.r.gives
		}
		who := fmt.Sprintf("%s:%d", c.host, in)
		if c.r.taken[out] != "" && c.r.taken[out] != who {
			err = errPortRefused
			return
		}
		c.r.taken[out] = who
		addr, ttl = netip.AddrPortFrom(netip.MustParseAddr(c.r.ip), out), time.Hour
	})
	return addr, ttl, err
}

func (c *routerClient) Unmap(_ context.Context, _, out uint16) error {
	c.r.lock(func() { delete(c.r.taken, out) })
	return nil
}

type change struct{ old, cur netip.AddrPort }

// watched starts m with what clients returns at each probe, and gives what the
// handler is told. The handler checks that Current says the same.
func watched(t *testing.T, m *Manager, clients func() []Client) <-chan change {
	t.Helper()
	got := make(chan change, 16)
	m.newClients = func(context.Context) []Client { return clients() }
	m.probeTimeout = time.Second
	m.minRefresh = time.Hour
	if len(m.retryBackoff) != 1 { // else the test has set its own
		m.retryBackoff = []time.Duration{10 * time.Millisecond}
	}
	m.OnChange(func(old, cur netip.AddrPort) {
		if now := m.Current(); now != cur {
			t.Errorf("told %v -> %v, and Current says %v", old, cur, now)
		}
		got <- change{old, cur}
	})
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Stop)
	return got
}

func next(t *testing.T, got <-chan change) change {
	t.Helper()
	select {
	case c := <-got:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no change")
		return change{}
	}
}

func outside(ip string, port uint16) netip.AddrPort {
	return netip.AddrPortFrom(netip.MustParseAddr(ip), port)
}

func TestOutsidePorts(t *testing.T) {
	for i := range 20000 {
		id := fmt.Sprintf("node-%d", i)
		ports := OutsidePorts(id)
		if len(ports) != 4 {
			t.Fatalf("%s: %v, want 4 ports", id, ports)
		}
		for j, p := range ports {
			if p < 20000 || p > 59999 || slices.Contains(ports[:j], p) {
				t.Fatalf("%s: %v, want different ports in 20000-59999", id, ports)
			}
		}
	}
	// A new release must ask for the same ports: a changed formula moves every
	// machine's port at once.
	if got, want := OutsidePorts("3f0c7a52-6d1e-4b7e-9a51-0d8f6c2b1e90"), []uint16{21105, 57499, 26534, 27540}; !slices.Equal(got, want) {
		t.Errorf("the ports of a node are %v, were %v", got, want)
	}
}

func TestManager_RefusedPortLeadsToTheNext(t *testing.T) {
	r, ports := newRouter("203.0.113.7"), OutsidePorts("node")
	r.taken[ports[0]], r.taken[ports[1]] = "other:4242", "other:4243"
	m := New(silentLogger(), 4242, "node")
	got := watched(t, m, func() []Client { return []Client{r.from("me")} })
	if c := next(t, got); c.cur != outside(r.ip, ports[2]) {
		t.Fatalf("got %v, want port %d", c.cur, ports[2])
	}
	if asked := r.requests(); !slices.Equal(asked, ports[:3]) {
		t.Errorf("asked for %v, want %v", asked, ports[:3])
	}
	m.Stop()
	if who := r.holds(ports[2]); who != "" {
		t.Errorf("port %d still leads to %s after Stop", ports[2], who)
	}
	if r.holds(ports[0]) != "other:4242" {
		t.Error("Stop removed the mapping of another machine")
	}
}

func TestMapFirst(t *testing.T) {
	ports := OutsidePorts("node")
	r := newRouter("203.0.113.7")
	for _, p := range ports {
		r.taken[p] = "other:4242"
	}
	if _, _, err := mapFirst(context.Background(), r.from("me"), 4242, ports); !errors.Is(err, errPortRefused) {
		t.Errorf("all refused: %v", err)
	}
	if !slices.Equal(r.asked, ports) {
		t.Errorf("asked for %v, want each of %v once", r.asked, ports)
	}
	r = newRouter("203.0.113.7")
	r.err = errors.New("not authorized")
	if _, _, err := mapFirst(context.Background(), r.from("me"), 4242, ports); !errors.Is(err, r.err) {
		t.Errorf("an error that is not about the port became %v", err)
	}
	if len(r.asked) != 1 {
		t.Errorf("asked for %v after an error that is not about the port", r.asked)
	}
}

// Once all four are taken there is no mapping, and when one is free again the
// Manager gets it by itself.
func TestManager_AllPortsRefused(t *testing.T) {
	r, ports := newRouter("203.0.113.7"), OutsidePorts("node")
	for _, p := range ports {
		r.taken[p] = "other:4242"
	}
	m := New(silentLogger(), 4242, "node")
	got := watched(t, m, func() []Client { return []Client{r.from("me")} })
	select {
	case c := <-got:
		t.Fatalf("told %v although every port is refused", c)
	case <-time.After(100 * time.Millisecond):
	}
	r.lock(func() { delete(r.taken, ports[0]) })
	if c := next(t, got); c.cur != outside(r.ip, ports[0]) {
		t.Errorf("got %v, want port %d", c.cur, ports[0])
	}
}

func TestManager_Renewal(t *testing.T) {
	r, ports := newRouter("203.0.113.7"), OutsidePorts("node")
	r.gives = 61234 // not what was asked for
	m := New(silentLogger(), 4242, "node")
	got := make(chan change, 16)
	m.SetClients([]Client{r.from("me")})
	m.minRefresh = 30 * time.Millisecond
	m.newClients = func(context.Context) []Client { return []Client{shortLease{r.from("me")}} }
	m.OnChange(func(old, cur netip.AddrPort) { got <- change{old, cur} })
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	first := outside(r.ip, 61234)
	if c := next(t, got); c != (change{cur: first}) {
		t.Fatalf("told %v, want the granted port", c)
	}

	r.lock(func() { r.gives = 0; r.asked = nil })
	time.Sleep(200 * time.Millisecond)
	if asked := r.requests(); len(asked) == 0 || slices.ContainsFunc(asked, func(p uint16) bool { return p != 61234 }) {
		t.Fatalf("renewals asked for %v, want the granted 61234", asked)
	}

	r.lock(func() { r.gives = 61235 })
	second := outside(r.ip, 61235)
	if c := next(t, got); c != (change{first, second}) {
		t.Fatalf("told %v, want %v -> %v", c, first, second)
	}

	// Three failed renewals: withdrawn, and the next probe starts over.
	r.lock(func() { r.gives = 0; r.err = errors.New("silence") })
	if c := next(t, got); c != (change{old: second}) {
		t.Fatalf("told %v, want the withdrawal of %v", c, second)
	}
	r.lock(func() { r.err = nil })
	m.ReProbe()
	if c := next(t, got); c != (change{cur: outside(r.ip, ports[0])}) {
		t.Fatalf("told %v, want the first port %d again", c, ports[0])
	}
}

// shortLease makes the Manager renew as often as minRefresh allows.
type shortLease struct{ Client }

func (c shortLease) Map(ctx context.Context, in, out uint16) (netip.AddrPort, time.Duration, error) {
	addr, _, err := c.Client.Map(ctx, in, out)
	return addr, 0, err
}

// Out of the house to a network that opens no ports, to one whose router does,
// and home again. Each probe asks the router of the network it runs in.
func TestManager_Moves(t *testing.T) {
	home, office := newRouter("203.0.113.7"), newRouter("203.0.113.8")
	var mu sync.Mutex
	here := home
	move := func(m *Manager, r *router) {
		mu.Lock()
		here = r
		mu.Unlock()
		m.ReProbe()
	}
	port := OutsidePorts("node")[0]
	atHome, atOffice := outside(home.ip, port), outside(office.ip, port)
	m := New(silentLogger(), 4242, "node")
	// Only ReProbe asks again. A retry between the move and its ReProbe finds the
	// new router first, and the ReProbe then drops and maps the same port again:
	// one change more than expected here.
	m.retryBackoff = []time.Duration{time.Hour}
	got := watched(t, m, func() []Client {
		mu.Lock()
		defer mu.Unlock()
		if here == nil {
			return nil // no gateway
		}
		return []Client{here.from("me")}
	})
	if c := next(t, got); c != (change{cur: atHome}) {
		t.Fatalf("at home: %v", c)
	}
	move(m, nil)
	if c := next(t, got); c != (change{old: atHome}) {
		t.Fatalf("left home: %v", c)
	}
	select {
	case c := <-got:
		t.Fatalf("without a router: %v", c)
	case <-time.After(50 * time.Millisecond):
	}
	move(m, office)
	if c := next(t, got); c != (change{cur: atOffice}) {
		t.Fatalf("at the office: %v", c)
	}
	move(m, home)
	if c := next(t, got); c != (change{old: atOffice}) {
		t.Fatalf("left the office: %v", c)
	}
	if c := next(t, got); c != (change{cur: atHome}) {
		t.Fatalf("home again: %v", c)
	}
}

func TestManager_TwoNetworksOnOneDevice(t *testing.T) {
	r := newRouter("203.0.113.7")
	for _, n := range []struct {
		id string
		in uint16
	}{{"node-a", 4242}, {"node-b", 4243}} {
		m := New(silentLogger(), n.in, n.id)
		got := watched(t, m, func() []Client { return []Client{r.from("me")} })
		want := OutsidePorts(n.id)[0]
		if c := next(t, got); c.cur != outside(r.ip, want) {
			t.Errorf("%s: %v, want port %d", n.id, c.cur, want)
		}
		if who := r.holds(want); who != fmt.Sprintf("me:%d", n.in) {
			t.Errorf("port %d leads to %s", want, who)
		}
	}
}

// Stop ends it without telling the handler, also when a new probe was just
// asked for, and closes the port.
func TestManager_StopTellsNobody(t *testing.T) {
	for range 50 {
		r := newRouter("203.0.113.7")
		m := New(silentLogger(), 4242, "node")
		ctx, cancel := context.WithCancel(context.Background())
		got := make(chan change, 16)
		m.SetClients([]Client{r.from("me")})
		m.OnChange(func(old, cur netip.AddrPort) { got <- change{old, cur} })
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		c := next(t, got)
		cancel() // as meshInstance.close does
		m.ReProbe()
		m.Stop()
		select {
		case c := <-got:
			t.Fatalf("told %v on Stop", c)
		default:
		}
		if who := r.holds(c.cur.Port()); who != "" {
			t.Fatalf("the port still leads to %s", who)
		}
	}
}

// Every probe has clients of its own, so none knows the service that an
// earlier one found.
func TestDefaultClientsAreNew(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a, b := defaultClients(ctx), defaultClients(ctx)
	if len(a) == 0 || a[0].Name() != "upnp" || a[0] == b[0] {
		t.Errorf("clients of two probes: %v, %v", a, b)
	}
}

// igd is a router's UPnP service. add answers AddPortMapping with an error
// code, or 0.
func igd(t *testing.T, add func(out, in, lease int) int) (c *UPnP, deleted func() string) {
	t.Helper()
	var mu sync.Mutex
	var gone string
	field := func(body, name string) string {
		_, rest, _ := strings.Cut(body, "<"+name+">")
		v, _, _ := strings.Cut(rest, "<")
		return v
	}
	num := func(body, name string) int { n, _ := strconv.Atoi(field(body, name)); return n }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch action := r.Header.Get("SOAPAction"); {
		case strings.Contains(action, "AddPortMapping"):
			if code := add(num(body, "NewExternalPort"), num(body, "NewInternalPort"), num(body, "NewLeaseDuration")); code != 0 {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprintf(w, "<errorCode>%d</errorCode>", code)
			}
		case strings.Contains(action, "DeletePortMapping"):
			gone = field(body, "NewExternalPort")
		default:
			fmt.Fprint(w, `<Envelope><Body><GetExternalIPAddressResponse><NewExternalIPAddress>203.0.113.7</NewExternalIPAddress></GetExternalIPAddressResponse></Body></Envelope>`)
		}
	}))
	t.Cleanup(srv.Close)
	c = NewUPnP()
	c.service = &upnpService{ControlURL: srv.URL, ServiceType: "urn:schemas-upnp-org:service:WANIPConnection:1"}
	return c, func() string { mu.Lock(); defer mu.Unlock(); return gone }
}

func TestUPnP_OutsidePort(t *testing.T) {
	ports := []uint16{30001, 30002, 30003, 30004}
	for _, tc := range []struct {
		name string
		add  func(out, in, lease int) int
		want uint16 // 0: no mapping
		asks int
	}{
		{"granted", func(int, int, int) int { return 0 }, 30001, 1},
		{"718, then 729", func(out, _, _ int) int { return map[int]int{30001: 718, 30002: 729}[out] }, 30003, 3},
		{"all taken", func(int, int, int) int { return 718 }, 0, 4},
		{"not authorized", func(int, int, int) int { return 606 }, 0, 1},
		{"same port wanted", func(out, in, _ int) int {
			if out != in {
				return 724
			}
			return 0
		}, 4242, 2},
		{"same port wanted, and taken", func(out, in, _ int) int {
			if out != in {
				return 724
			}
			return 718
		}, 0, 2},
		{"permanent leases, first port taken", func(out, _, lease int) int {
			switch {
			case lease != 0:
				return 725
			case out == 30001:
				return 718
			}
			return 0
		}, 30002, 4},
		{"permanent leases, same port", func(out, in, lease int) int {
			switch {
			case out != in:
				return 724
			case lease != 0:
				return 725
			}
			return 0
		}, 4242, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asks := 0
			c, deleted := igd(t, func(out, in, lease int) int {
				asks++
				if in != 4242 {
					t.Errorf("inside port %d", in)
				}
				return tc.add(out, in, lease)
			})
			got, _, err := mapFirst(context.Background(), c, 4242, ports)
			if got.Port() != tc.want || (err == nil) != (tc.want != 0) {
				t.Errorf("got %v, %v, want port %d", got, err, tc.want)
			}
			if asks != tc.asks {
				t.Errorf("%d requests, want %d", asks, tc.asks)
			}
			if err != nil {
				return
			}
			if err := c.Unmap(context.Background(), 4242, got.Port()); err != nil {
				t.Error(err)
			}
			if want := fmt.Sprint(tc.want); deleted() != want {
				t.Errorf("removed port %s, want %s", deleted(), want)
			}
		})
	}
}

// What goes over the wire: the outside port that is asked for, the inside port,
// and the port that the router chose.
func TestNATPMPAndPCP_OutsidePort(t *testing.T) {
	refuse := uint16(30001)
	server := newMockNATPMPServer(t, func(req []byte) ([]byte, bool) {
		switch {
		case req[0] == pcpVersion:
			if in := binary.BigEndian.Uint16(req[40:42]); in != 4242 {
				t.Errorf("PCP: inside port %d", in)
			}
			resp := buildPCPMapResponseFor(req, binary.BigEndian.Uint16(req[42:44])+1000, [4]byte{203, 0, 113, 7}, 7200)
			if binary.BigEndian.Uint16(req[42:44]) == refuse {
				resp[3] = pcpRCCannotProvideExternal
			}
			return resp, true
		case req[1] == natpmpOpExternalAddr:
			return extAddrResponse(natpmpRCSuccess, [4]byte{203, 0, 113, 7}), true
		}
		in, out := binary.BigEndian.Uint16(req[4:6]), binary.BigEndian.Uint16(req[6:8])
		if in != 4242 {
			t.Errorf("NAT-PMP: inside port %d", in)
		}
		if out == refuse {
			return mapResponse(natpmpRCOutOfResources, in, 0, 0), true
		}
		return mapResponse(natpmpRCSuccess, in, out+1000, 7200), true
	})
	testOverrideDialPort = server.Port()
	t.Cleanup(func() { testOverrideDialPort = 0 })
	gw := netip.MustParseAddr("127.0.0.1")
	for _, c := range []Client{NewNATPMP(gw), NewPCP(gw)} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		got, _, err := mapFirst(ctx, c, 4242, []uint16{refuse, 30002})
		cancel()
		if err != nil || got != outside("203.0.113.7", 31002) {
			t.Errorf("%s: got %v, %v, want the port that the router chose for 30002", c.Name(), got, err)
		}
	}
}

// A router that restarted has forgotten the port. After the first failed
// renewal the next ones follow soon, not after half a lease each.
func TestManager_FailedRenewalIsRepeatedSoon(t *testing.T) {
	const lease = 2 * time.Second
	var mu sync.Mutex
	var failed []time.Time
	first := true
	m := New(silentLogger(), 4242, "node")
	m.minRefresh = 20 * time.Millisecond
	m.SetClients([]Client{&stubClient{name: "router", mapFn: func(uint16) (netip.AddrPort, time.Duration, error) {
		mu.Lock()
		defer mu.Unlock()
		if first {
			first = false
			return outside("203.0.113.7", 30000), lease, nil
		}
		failed = append(failed, time.Now())
		return netip.AddrPort{}, 0, errors.New("no answer")
	}}})
	gone := make(chan struct{}, 1)
	m.OnChange(func(_, cur netip.AddrPort) {
		if !cur.IsValid() {
			gone <- struct{}{}
		}
	})
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	select {
	case <-gone:
	case <-time.After(10 * time.Second):
		t.Fatal("the address is still given out")
	}
	mu.Lock()
	defer mu.Unlock()
	if d := failed[2].Sub(failed[0]); d > lease/2 {
		t.Errorf("three renewals failed over %s, want less than %s", d, lease/2)
	}
}
