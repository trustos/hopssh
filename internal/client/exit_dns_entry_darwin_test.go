//go:build darwin

package client

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slackhq/nebula/udp"
	"github.com/trustos/hopssh/internal/scdns"
)

// fakeMac is what an exit changes of a Mac's DNS: the servers of the network
// services, and our entry. steps has the order things happened in.
type fakeMac struct {
	mu       sync.Mutex
	services map[string][]string
	entry    *scdns.Entry
	setErr   error
	again    bool // sync finds the entry gone
	syncs    int
	steps    []string
	scutil   string
}

func withFakeMac(t *testing.T) *fakeMac {
	t.Helper()
	m := &fakeMac{services: map[string][]string{"Wi-Fi": {"Empty"}, "Ethernet": {"192.0.2.53"}}}
	prevExec, prevEntry, prevTake := exitExec, exitDNSEntry, exitDNSTake
	t.Cleanup(func() { exitExec, exitDNSEntry, exitDNSTake = prevExec, prevEntry, prevTake })
	exitDNSTake = 50 * time.Millisecond
	exitDNSEntry.set = func(e scdns.Entry) error {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.steps = append(m.steps, "entry")
		if m.setErr != nil {
			return m.setErr
		}
		m.entry = &e
		return nil
	}
	exitDNSEntry.clear = func() error {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.steps = append(m.steps, "entry gone")
		m.entry = nil
		return nil
	}
	exitDNSEntry.sync = func() (bool, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.syncs++
		return m.again, nil
	}
	exitExec = func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		argv := append([]string{name}, args...)
		m.steps = append(m.steps, strings.Join(argv, " "))
		switch {
		case name == "scutil":
			return []byte(m.scutil), nil
		case name != "networksetup":
			return nil, nil
		case args[0] == "-listallnetworkservices":
			out := "An asterisk (*) denotes that a network service is disabled.\n"
			for _, s := range []string{"Wi-Fi", "Ethernet"} {
				out += s + "\n"
			}
			return []byte(out), nil
		case args[0] == "-getdnsservers":
			if s := m.services[args[1]]; !reflect.DeepEqual(s, []string{"Empty"}) {
				return []byte(strings.Join(s, "\n") + "\n"), nil
			}
			return []byte("There aren't any DNS Servers set on " + args[1] + ".\n"), nil
		case args[0] == "-setdnsservers":
			m.services[args[1]] = slices.Clone(args[2:])
		}
		return nil, nil
	}
	return m
}

func (m *fakeMac) want(t *testing.T, what, wifi, ethernet string) {
	t.Helper()
	if got := m.services["Wi-Fi"]; !reflect.DeepEqual(got, []string{wifi}) {
		t.Errorf("%s: Wi-Fi has %v, want %s", what, got, wifi)
	}
	if got := m.services["Ethernet"]; !reflect.DeepEqual(got, []string{ethernet}) {
		t.Errorf("%s: Ethernet has %v, want %s", what, got, ethernet)
	}
}

func TestExitDNSUp_Entry(t *testing.T) {
	withExitConfigDir(t)
	m := withFakeMac(t)
	via := netip.MustParseAddr("10.42.1.2")
	if err := exitDNSUp(nil, "utun4", via); err != nil {
		t.Fatal(err)
	}
	if want := (scdns.Entry{Service: "hopssh-exit", Iface: "utun4", Server: via, Order: 1}); m.entry == nil || *m.entry != want {
		t.Errorf("entry %+v, want %+v", m.entry, want)
	}
	m.want(t, "in use", "10.42.1.2", "10.42.1.2")

	// With no other VPN's DNS the services are enough.
	m.setErr = errors.New("configd is busy")
	if err := exitDNSUp(nil, "utun5", via); err != nil {
		t.Errorf("an entry that can't be put: %v", err)
	}
}

// A service whose servers can't be read is left alone: there would be nothing
// to give it back, and the exit's address would stay on it.
func TestExitDNSUp_UnreadableService(t *testing.T) {
	withExitConfigDir(t)
	m := withFakeMac(t)
	fake, bad := exitExec, true
	exitExec = func(ctx context.Context, in, name string, args ...string) ([]byte, error) {
		if bad && len(args) == 2 && args[0] == "-getdnsservers" && args[1] == "Ethernet" {
			return nil, errors.New("timed out")
		}
		return fake(ctx, in, name, args...)
	}
	if err := exitDNSUp(nil, "utun4", netip.MustParseAddr("10.42.1.2")); err != nil {
		t.Fatal(err)
	}
	m.want(t, "in use", "10.42.1.2", "192.0.2.53")
	bad = false
	if err := restoreDarwinDNS(); err != nil {
		t.Fatal(err)
	}
	m.want(t, "off", "Empty", "192.0.2.53")
}

// The entry goes before the routes: once those are gone, nobody answers.
func TestExitUseDown_EntryFirst(t *testing.T) {
	withExitConfigDir(t)
	withExitHostRoutes(t)
	prevIf := udp.BoundInterface()
	t.Cleanup(func() { udp.SetBoundInterface(prevIf) })
	m := withFakeMac(t)
	if err := exitDNSUp(nil, "utun4", netip.MustParseAddr("10.42.1.2")); err != nil {
		t.Fatal(err)
	}
	m.steps = nil
	if err := exitUseDown(nil, ""); err != nil {
		t.Fatal(err)
	}
	if m.entry != nil || len(m.steps) == 0 || m.steps[0] != "entry gone" {
		t.Errorf("entry %+v, steps:\n%s", m.entry, strings.Join(m.steps, "\n"))
	}
	m.want(t, "off", "Empty", "192.0.2.53")
	if _, err := os.Stat(darwinDNSFile()); !os.IsNotExist(err) {
		t.Errorf("the saved servers stay: %v", err)
	}
}

// Servers someone sets while an exit is in use are theirs: they are there
// after it, also when the exit took the service again in between.
func TestExitDNS_ServersSetMeanwhile(t *testing.T) {
	a, b := netip.MustParseAddr("10.42.1.2"), netip.MustParseAddr("10.42.1.3")
	up := func(t *testing.T, via netip.Addr) {
		t.Helper()
		if err := exitDNSUp(nil, "utun4", via); err != nil {
			t.Fatal(err)
		}
	}
	down := func(t *testing.T) {
		t.Helper()
		if err := restoreDarwinDNS(); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("not taken again", func(t *testing.T) {
		withExitConfigDir(t)
		m := withFakeMac(t)
		up(t, a)
		m.services["Wi-Fi"] = []string{"9.9.9.9"}
		m.services["Ethernet"] = []string{"Empty"}
		down(t)
		m.want(t, "off", "9.9.9.9", "Empty")
	})
	t.Run("taken again", func(t *testing.T) {
		withExitConfigDir(t)
		m := withFakeMac(t)
		up(t, a)
		m.services["Wi-Fi"] = []string{"9.9.9.9"}
		up(t, a)
		m.want(t, "again", "10.42.1.2", "10.42.1.2")
		down(t)
		m.want(t, "off", "9.9.9.9", "192.0.2.53")
	})
	t.Run("another exit's are not someone's", func(t *testing.T) {
		withExitConfigDir(t)
		m := withFakeMac(t)
		up(t, a)
		up(t, b)
		up(t, a)
		down(t)
		m.want(t, "off", "Empty", "192.0.2.53")
	})
	t.Run("the file of an older version", func(t *testing.T) {
		withExitConfigDir(t)
		m := withFakeMac(t)
		if err := os.WriteFile(darwinDNSFile(), []byte(`{"Wi-Fi":["Empty"],"Ethernet":["192.0.2.53"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		m.services["Wi-Fi"], m.services["Ethernet"] = []string{"10.42.1.9"}, []string{"10.42.1.9"}
		up(t, a)
		down(t)
		m.want(t, "off", "Empty", "192.0.2.53")
	})
}

const scutilOurs = `DNS configuration

resolver #1
  nameserver[0] : 10.42.1.2
  if_index : 37 (utun4)
  flags    : Supplemental, Request A records
  order    : 1

`

func TestExitForeignDNS(t *testing.T) {
	if _, err := defaultRouteIndex(); err != nil {
		t.Skipf("no default route: %v", err)
	}
	withExitConfigDir(t)
	m := withFakeMac(t)
	tailscale := strings.ReplaceAll(scutilTailscale, "24 (utun3)", "9999 (utun3)")
	_, rest, _ := strings.Cut(tailscale, "DNS configuration\n")

	// With no exit in use there is nothing to be in place of.
	m.scutil = tailscale
	if err := exitForeignDNS(); err != nil {
		t.Errorf("no exit in use: %v", err)
	}

	inst := testInstance(t, "home", t.TempDir())
	inst.exitRt.dns = netip.MustParseAddr("10.42.1.2")
	exitInstances.Store("home", inst)
	t.Cleanup(func() { exitInstances.Delete("home") })
	m.scutil = scutilOurs + rest
	if err := exitForeignDNS(); err != nil {
		t.Errorf("in use, ours first: %v", err)
	}
	m.scutil = tailscale
	if err := exitForeignDNS(); err == nil || !strings.Contains(err.Error(), "Tailscale answers") {
		t.Errorf("in use, ours not there: %v", err)
	}
	// macOS takes a moment.
	exitDNSTake = 5 * time.Second
	time.AfterFunc(100*time.Millisecond, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.scutil = scutilOurs + rest
	})
	if err := exitForeignDNS(); err != nil {
		t.Errorf("ours came a moment later: %v", err)
	}
}

// Another VPN's resolver that answers does not prove the exit's does.
func TestExitCheckDNS_AnsweredByAnother(t *testing.T) {
	if _, err := defaultRouteIndex(); err != nil {
		t.Skipf("no default route: %v", err)
	}
	withExitConfigDir(t)
	m := withFakeMac(t)
	ps, pl := exitDNSSettle, exitDNSLookup
	t.Cleanup(func() { exitDNSSettle, exitDNSLookup = ps, pl })
	exitDNSSettle = 0
	exitDNSLookup = func(context.Context, string) error { return nil }
	inst := testInstance(t, "home", t.TempDir())
	inst.exitRt.dns = netip.MustParseAddr("10.42.1.2")
	exitInstances.Store("home", inst)
	t.Cleanup(func() { exitInstances.Delete("home") })

	m.scutil = scutilOurs
	if err := exitCheckDNS(context.Background()); err != nil {
		t.Errorf("ours: %v", err)
	}
	m.scutil = strings.ReplaceAll(scutilTailscale, "24 (utun3)", "9999 (utun3)")
	if err := exitCheckDNS(context.Background()); err == nil {
		t.Error("the answer of another VPN's resolver passed for the exit's")
	}
}

// The entry is looked after for as long as the exit is in use, and no longer:
// a tick that comes after the teardown would put it again.
func TestExitLoopKeepsTheEntry(t *testing.T) {
	withExitConfigDir(t)
	withExitHostRoutes(t)
	m := withFakeMac(t)
	if err := refreshExitHostRoutes(); err != nil || m.syncs != 0 {
		t.Fatalf("no exit in use: %v, looked %d times", err, m.syncs)
	}
	inst := testInstance(t, "home", t.TempDir())
	if err := claimExitUse(inst); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseExitUse(inst) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); runExitHostRoutes(ctx, time.Millisecond) }()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		m.mu.Lock()
		n := m.syncs
		m.mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the loop never looked at the entry")
		}
	}
	cancel()
	<-done
}
