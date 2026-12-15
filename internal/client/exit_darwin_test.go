package client

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slackhq/nebula/udp"
)

// The real routing table, read only: the interface of the default route is
// the one route(8) names, and the halves can be read.
func TestDarwinRoutingTable_System(t *testing.T) {
	out, err := exec.Command("route", "-n", "get", "default").Output()
	if err != nil {
		t.Skipf("no default route: %v", err)
	}
	var want string
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), ":"); ok && k == "interface" {
			want = strings.TrimSpace(v)
		}
	}
	if want == "" {
		t.Skip("route(8) names no interface")
	}
	got, err := exitPhysicalInterface("")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("default route by %s, route(8) says %s", got, want)
	}
	if _, _, err := darwinHalves(); err != nil {
		t.Fatal(err)
	}
}

// TestExitUseUpHostRoutesBeforeQuarters_System: the /32 of a next-hop must go
// into the table before the quarters do. With the quarters there first, the
// route to a peer's public endpoint is the tunnel's, the batched send that
// carries the tunnel's own packets is refused "network is unreachable", and
// the device has no internet (v0.11.40: engaging an exit killed every
// connection on the Mac). The routing table is read for real; the commands
// are only recorded.
func TestExitUseUpHostRoutesBeforeQuarters_System(t *testing.T) {
	if _, err := defaultRouteIndex(); err != nil {
		t.Skipf("no default route: %v", err)
	}
	withExitConfigDir(t)
	prevIf := udp.BoundInterface()
	t.Cleanup(func() { udp.SetBoundInterface(prevIf) })
	withExitHostRoutes(t)
	withControlPlaneAddrs(t, "203.0.113.7")

	calls := stubExitExec(t, nil)
	if err := exitUseUp(nil, "utun9", netip.MustParseAddr("10.42.1.7")); err != nil {
		if strings.Contains(err.Error(), "another VPN") {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	host, quarter := -1, -1
	for i, c := range *calls {
		line := strings.Join(c.argv, " ")
		switch {
		case strings.HasPrefix(line, "route -n add -host 203.0.113.7"):
			if len(c.argv) < 6 {
				t.Errorf("%q names no next hop", line)
			}
			if host < 0 {
				host = i
			}
		case line == "route -n add -net 0.0.0.0/2 -interface utun9":
			if quarter < 0 {
				quarter = i
			}
		}
	}
	if host < 0 {
		t.Fatalf("no host route for the control plane's address; ran:\n%s", joinCalls(*calls))
	}
	if quarter < 0 {
		t.Fatalf("the quarters were not added; ran:\n%s", joinCalls(*calls))
	}
	if host > quarter {
		t.Errorf("the host route came at %d, after the quarters at %d:\n%s", host, quarter, joinCalls(*calls))
	}
}

// TestSyncExitHostRoutes_System: the addresses Nebula sends its own packets
// to — here a lighthouse from a network's config and the control plane's
// cached address — each get a /32, while an address inside the network's own
// range gets none (the instance's meshSubnet feeds the filter); the set is
// recorded for a crash; and a refresh that changes nothing runs no command at
// all. The on-link case is left to TestDarwinHostRouteNeeded, which fixes the
// physical network instead of reading this machine's.
func TestSyncExitHostRoutes_System(t *testing.T) {
	if _, err := defaultRouteIndex(); err != nil {
		t.Skipf("no default route: %v", err)
	}
	dir := withExitConfigDir(t)
	netDir := filepath.Join(dir, "lh")
	if err := os.MkdirAll(netDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(netDir, "nebula.yaml"),
		[]byte("lighthouse:\n  hosts:\n    - 198.51.100.9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exitInstances.Store("lh", &meshInstance{
		enrollment:       &Enrollment{Name: "lh", Endpoint: "https://hopssh.com:9473"},
		customDir:        netDir,
		cachedMeshSubnet: netip.MustParsePrefix("10.42.1.0/24"),
	})
	t.Cleanup(func() { exitInstances.Delete("lh") })
	withExitHostRoutes(t)
	withControlPlaneAddrs(t, "203.0.113.7", "10.42.1.2")

	added := func(calls []exitCall) map[string]bool {
		got := map[string]bool{}
		for _, c := range calls {
			if len(c.argv) >= 5 && c.argv[0] == "route" && c.argv[3] == "-host" && c.argv[2] == "add" {
				got[c.argv[4]] = true
			}
		}
		return got
	}

	calls := stubExitExec(t, nil)
	if err := syncExitHostRoutes(); err != nil {
		t.Fatalf("%v: ran\n%s", err, joinCalls(*calls))
	}
	want := map[string]bool{"198.51.100.9": true, "203.0.113.7": true}
	if got := added(*calls); !reflect.DeepEqual(got, want) {
		t.Errorf("host routes: got %v, want %v", got, want)
	}

	// The record a teardown after a crash goes by.
	b, err := os.ReadFile(darwinHostRoutesFile())
	if err != nil {
		t.Fatalf("nothing was recorded: %v", err)
	}
	var saved darwinHostRoutesSave
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved.Addrs, []string{"198.51.100.9", "203.0.113.7"}) {
		t.Errorf("%s: %q", darwinHostRoutesFile(), saved.Addrs)
	}

	*calls = nil
	if err := syncExitHostRoutes(); err != nil {
		t.Fatal(err)
	}
	if len(*calls) > 0 {
		t.Errorf("a refresh that changes nothing ran:\n%s", joinCalls(*calls))
	}

	*calls = nil
	if err := clearExitHostRoutes(); err != nil {
		t.Fatal(err)
	}
	var del []string
	for _, c := range *calls {
		if len(c.argv) >= 5 && c.argv[0] == "route" && c.argv[2] == "delete" && c.argv[3] == "-host" {
			del = append(del, c.argv[4])
		}
	}
	if !reflect.DeepEqual(del, []string{"198.51.100.9", "203.0.113.7"}) {
		t.Errorf("teardown deleted %q, want both", del)
	}
	if _, err := os.Stat(darwinHostRoutesFile()); !os.IsNotExist(err) {
		t.Errorf("the record survived the teardown: %v", err)
	}
}

// withExitHostRoutes starts a test with no host routes of our own recorded,
// and leaves the package's state as it found it: one test's set is another
// test's "already there, nothing to do".
func withExitHostRoutes(t *testing.T) {
	t.Helper()
	prevGW, prevAddrs := darwinHostRoutes.gw, darwinHostRoutes.addrs
	darwinHostRoutes.gw, darwinHostRoutes.addrs = netip.Addr{}, nil
	t.Cleanup(func() { darwinHostRoutes.gw, darwinHostRoutes.addrs = prevGW, prevAddrs })
}

// withControlPlaneAddrs stands in for exitBypassDial's cache of the control
// plane's addresses, which is one of the next-hops that needs a route.
func withControlPlaneAddrs(t *testing.T, ips ...string) {
	t.Helper()
	cpAddrs.Lock()
	prev := cpAddrs.m
	cpAddrs.m = map[string][]string{"hopssh.com": ips}
	cpAddrs.Unlock()
	t.Cleanup(func() {
		cpAddrs.Lock()
		cpAddrs.m = prev
		cpAddrs.Unlock()
	})
}

// joinCalls renders the commands stubExitExec recorded, for a failure message.
func joinCalls(calls []exitCall) string {
	var b strings.Builder
	for _, c := range calls {
		b.WriteString(strings.Join(c.argv, " "))
		b.WriteString("\n")
	}
	return b.String()
}

// TestExitInterfaceChanged_RebindsEverySocket: the watcher's network change
// must rebind the sockets of the networks whose own watcher has not ticked
// yet, which SetBoundInterface alone does not do.
func TestExitInterfaceChanged_RebindsEverySocket(t *testing.T) {
	src, err := os.ReadFile("exit_darwin.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	i := strings.Index(body, "func exitInterfaceChanged()")
	if i < 0 {
		t.Fatal("exitInterfaceChanged not found")
	}
	end := strings.Index(body[i:], "\n}\n")
	if end < 0 {
		t.Fatal("exitInterfaceChanged has no end")
	}
	fn := body[i : i+end]
	if !strings.Contains(fn, "bindNebulaSockets(") {
		t.Error("exitInterfaceChanged must call bindNebulaSockets: the other networks' sockets keep the old interface until their own watcher fires")
	}
	if strings.Contains(fn, "udp.SetBoundInterface(") {
		t.Error("exitInterfaceChanged sets the bound interface without rebinding: no live socket follows the new interface")
	}
}

// TestExitHostRoutesRefreshDuringTeardown: a refresh that is adding a route
// when the exit is turned off must not leave it, or its record, behind.
func TestExitHostRoutesRefreshDuringTeardown(t *testing.T) {
	if _, err := defaultRouteIndex(); err != nil {
		t.Skipf("no default route: %v", err)
	}
	withExitConfigDir(t)
	withExitHostRoutes(t)
	withControlPlaneAddrs(t, "203.0.113.7")
	inst := testInstance(t, "home", t.TempDir())
	if err := claimExitUse(inst); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseExitUse(inst) })

	var mu sync.Mutex
	table := map[string]bool{}
	var once sync.Once
	adding, goOn := make(chan struct{}), make(chan struct{})
	orig := exitExec
	t.Cleanup(func() { exitExec = orig })
	exitExec = func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		argv := append([]string{name}, args...)
		if len(argv) < 5 || argv[3] != "-host" {
			return nil, nil
		}
		if argv[2] == "add" {
			once.Do(func() { close(adding) })
			<-goOn
		}
		mu.Lock()
		defer mu.Unlock()
		if argv[2] == "add" {
			table[argv[4]] = true
		} else {
			delete(table, argv[4])
		}
		return nil, nil
	}

	refreshed, cleared := make(chan error, 1), make(chan error, 1)
	go func() { refreshed <- refreshExitHostRoutes() }()
	<-adding
	releaseExitUse(inst)
	go func() { cleared <- clearExitHostRoutes() }()
	// Time for a teardown that does not wait for the refresh to finish first.
	time.Sleep(100 * time.Millisecond)
	close(goOn)
	for _, c := range []chan error{refreshed, cleared} {
		if err := <-c; err != nil {
			t.Fatal(err)
		}
	}
	// The next tick finds no exit in use.
	if err := refreshExitHostRoutes(); err != nil {
		t.Fatal(err)
	}
	if len(table) > 0 {
		t.Errorf("routes left after the teardown: %v", table)
	}
	if _, err := os.Stat(darwinHostRoutesFile()); !os.IsNotExist(err) {
		t.Errorf("the record survived the teardown: %v", err)
	}
}

// TestExitHostRoutesLoopFollowsTheNetwork: the refresh runs on the network
// that uses the exit now, not on the first that did, and a teardown ends it.
func TestExitHostRoutesLoopFollowsTheNetwork(t *testing.T) {
	if _, err := defaultRouteIndex(); err != nil {
		t.Skipf("no default route: %v", err)
	}
	withExitConfigDir(t)
	withExitHostRoutes(t)
	withControlPlaneAddrs(t, "203.0.113.7")
	inst := testInstance(t, "home", t.TempDir())
	if err := claimExitUse(inst); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseExitUse(inst) })
	added := make(chan struct{}, 1)
	orig := exitExec
	exitExec = func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "add" {
			select {
			case added <- struct{}{}:
			default:
			}
		}
		return nil, nil
	}
	every := exitHostRoutesEvery
	exitHostRoutesEvery = 5 * time.Millisecond
	t.Cleanup(func() {
		stopExitHostRoutes()
		exitHostRoutesOp.Lock() // a tick in progress
		defer exitHostRoutesOp.Unlock()
		releaseExitUse(inst) // before the real commands are back
		exitExec, exitHostRoutesEvery = orig, every
	})
	// refreshed forgets the routes, so that a tick would add them again, and
	// reports whether one did.
	refreshed := func(wait time.Duration) bool {
		exitHostRoutesOp.Lock()
		darwinHostRoutes.Lock()
		darwinHostRoutes.gw, darwinHostRoutes.addrs = netip.Addr{}, nil
		darwinHostRoutes.Unlock()
		select {
		case <-added:
		default:
		}
		exitHostRoutesOp.Unlock()
		select {
		case <-added:
			return true
		case <-time.After(wait):
			return false
		}
	}

	first, endFirst := context.WithCancel(context.Background())
	second, endSecond := context.WithCancel(context.Background())
	defer endSecond()
	startExitHostRoutes(first)
	if !refreshed(5 * time.Second) {
		t.Fatal("no refresh on the first network")
	}
	startExitHostRoutes(second)
	endFirst()
	if !refreshed(5 * time.Second) {
		t.Fatal("the refresh ended with the first network")
	}
	stopExitHostRoutes()
	exitHostRoutesOp.Lock() // the tick that was under way
	exitHostRoutesOp.Unlock()
	if refreshed(100 * time.Millisecond) {
		t.Fatal("the refresh outlived the teardown")
	}
}
