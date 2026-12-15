package client

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

// `scutil --dns` of a Mac with Tailscale's DNS on, in the order macOS asks.
const scutilTailscale = `DNS configuration

resolver #1
  search domain[0] : example.ts.net
  nameserver[0] : 100.100.100.100
  nameserver[1] : fd7a:115c:a1e0::53
  if_index : 24 (utun3)
  flags    : Supplemental, Request A records, Request AAAA records
  order    : 100600

resolver #2
  nameserver[0] : 192.0.2.53
  if_index : 14 (en7)
  order    : 200000

DNS configuration (for scoped queries)

resolver #1
  nameserver[0] : 192.0.2.53
  if_index : 14 (en7)
`

// The same with the network's own listed first: the order decides.
var scutilReordered = func() string {
	first, scoped, _ := strings.Cut(scutilTailscale, "DNS configuration (for scoped queries)")
	parts := strings.Split(first, "resolver #")
	return parts[0] + "resolver #" + parts[2] + "resolver #" + parts[1] + "DNS configuration (for scoped queries)" + scoped
}()

// A VPN that answers only for its own domain, then the physical service.
const scutilPlain = `DNS configuration

resolver #1
  domain   : corp.example
  nameserver[0] : 10.8.0.1
  if_index : 24 (utun3)
  order    : 1000

resolver #2
  nameserver[0] : 10.42.1.2
  if_index : 14 (en7)
  order    : 200000
`

func TestForeignDNS(t *testing.T) {
	for _, c := range []struct {
		name, out string
		defIdx    int
		want      string // in the error, "" for none
	}{
		{"Tailscale answers", scutilTailscale, 14, "Tailscale answers"},
		{"another VPN", strings.ReplaceAll(scutilTailscale, "100.100.100.100", "10.8.0.1"), 14, "Another VPN (utun3)"},
		{"the built-in VPN", strings.ReplaceAll(strings.ReplaceAll(scutilTailscale, "100.100.100.100", "10.8.0.1"), "utun3", "ipsec0"), 14, "Another VPN (ipsec0)"},
		{"its tunnel is the default route too", scutilTailscale, 24, ""},
		{"listed first, asked second", scutilReordered, 14, "Tailscale answers"},
		{"the exit's, on the physical service", scutilPlain, 14, ""},
		{"wired and Wi-Fi", strings.ReplaceAll(scutilPlain, "14 (en7)", "16 (en0)"), 14, ""},
	} {
		r, ok := parsePrimaryResolver(c.out)
		if !ok {
			t.Fatalf("%s: no primary resolver", c.name)
		}
		err := foreignDNS(r, c.defIdx)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q (resolver %+v)", c.name, err, c.want, r)
		}
	}
	// Only the scoped part, or nothing: none.
	for _, out := range []string{"", "DNS configuration (for scoped queries)\n\nresolver #1\n  nameserver[0] : 192.0.2.53\n"} {
		if r, ok := parsePrimaryResolver(out); ok {
			t.Errorf("%q: %+v", out, r)
		}
	}
}

func TestExitDNSIsOurs(t *testing.T) {
	inst := testInstance(t, "home", t.TempDir())
	exitInstances.Store("home", inst)
	t.Cleanup(func() { exitInstances.Delete("home") })
	if ours, inUse := exitDNSIsOurs([]string{"10.42.1.2"}); ours || inUse {
		t.Error("no exit in use")
	}
	inst.exitRt.dns = netip.MustParseAddr("10.42.1.2")
	if ours, inUse := exitDNSIsOurs([]string{"10.42.1.2"}); !ours || !inUse {
		t.Error("the exit's own server is ours")
	}
	if ours, inUse := exitDNSIsOurs([]string{"100.100.100.100"}); ours || !inUse {
		t.Error("no other is")
	}
}

func TestAskSystemDNS(t *testing.T) {
	ps, pw, pa, pr, pl := exitDNSSettle, exitDNSWindow, exitDNSAsk, exitDNSRetry, exitDNSLookup
	t.Cleanup(func() {
		exitDNSSettle, exitDNSWindow, exitDNSAsk, exitDNSRetry, exitDNSLookup = ps, pw, pa, pr, pl
	})
	exitDNSSettle, exitDNSWindow, exitDNSAsk, exitDNSRetry = 0, 200*time.Millisecond, 20*time.Millisecond, time.Millisecond

	// A cached answer hides the failure until the cache is empty.
	cached := true
	exitDNSLookup = func(ctx context.Context, _ string) error {
		if cached {
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}
	err := askSystemDNS(context.Background(), func() error { cached = false; return nil })
	if err == nil {
		t.Error("a resolver that never answers passed")
	}

	// Slow to start, then fine.
	n := 0
	exitDNSLookup = func(context.Context, string) error {
		if n++; n < 6 {
			return errors.New("not yet")
		}
		return nil
	}
	if err := askSystemDNS(context.Background(), func() error { return nil }); err != nil {
		t.Errorf("a resolver that answers after some tries: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := askSystemDNS(ctx, func() error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("the network closed: %v", err)
	}
}

// withExitDNS stands in for the system's part of the trial.
func withExitDNS(t *testing.T, owner error, works func() error) {
	t.Helper()
	po, pw := exitDNSOwner, exitDNSWorks
	exitDNSOwner = func() error { return owner }
	exitDNSWorks = func(context.Context) error { return works() }
	t.Cleanup(func() { exitDNSOwner, exitDNSWorks = po, pw })
}

func TestTryExit(t *testing.T) {
	dead := errors.New("no name resolved")
	// SetAt ahead of this clock: the server's.
	at := time.Now().Add(time.Hour).UnixMilli()
	chosen := exitChoice{Via: "n7", SetAt: at, State: "ready", VpnIP: "10.42.1.7", Name: "alpha"}
	setup := func(t *testing.T, c exitChoice) *meshInstance {
		inst := exitTestInstance(t, "home", nil)
		if err := saveExitChoice(inst.dir(), c); err != nil {
			t.Fatal(err)
		}
		inst.exitRt.dns = netip.MustParseAddr("10.42.1.7") // in effect
		inst.exitTrial.chosen(c.Via)
		return inst
	}
	// check runs the trial: what is saved after it, whether it is still due,
	// and whether it left a reason.
	check := func(t *testing.T, inst *meshInstance, saved exitChoice, due, undone bool) {
		t.Helper()
		tryExit(inst)
		if got := loadExitChoice(inst.dir()); got != saved {
			t.Errorf("saved %+v, want %+v", got, saved)
		}
		if _, d, u := inst.exitTrial.state(); d != due || (u != nil) != undone {
			t.Errorf("due %v, undone %v; want %v, %v", d, u, due, undone)
		}
	}

	t.Run("names resolve: it stands, and is tried once", func(t *testing.T) {
		inst := setup(t, chosen)
		n := 0
		withExitDNS(t, nil, func() error { n++; return nil })
		check(t, inst, chosen, false, false)
		withExitDNS(t, dead, func() error { n++; return dead })
		check(t, inst, chosen, false, false)
		if n != 1 {
			t.Errorf("tried %d times", n)
		}
	})
	t.Run("no name resolves: taken back, later than the choice", func(t *testing.T) {
		inst := setup(t, chosen)
		withExitDNS(t, nil, func() error { return dead })
		check(t, inst, exitChoice{SetAt: at + 1}, false, true)
		if _, _, u := inst.exitTrial.state(); !errors.Is(u, errExitUndone) || !errors.Is(u, dead) {
			t.Errorf("undone: %v", u)
		}
	})
	t.Run("another VPN's DNS: taken back, not asked", func(t *testing.T) {
		inst := setup(t, chosen)
		withExitDNS(t, dead, func() error { t.Error("asked all the same"); return nil })
		check(t, inst, exitChoice{SetAt: at + 1}, false, true)
	})
	t.Run("a choice that stood: never tried", func(t *testing.T) {
		inst := exitTestInstance(t, "home", nil) // after a restart
		if err := saveExitChoice(inst.dir(), chosen); err != nil {
			t.Fatal(err)
		}
		inst.exitRt.dns = netip.MustParseAddr("10.42.1.7")
		withExitDNS(t, dead, func() error { return dead })
		check(t, inst, chosen, false, false)
	})
	t.Run("another choice while it was tried: that one stands, untried", func(t *testing.T) {
		inst := setup(t, chosen)
		later := exitChoice{Via: "n8", SetAt: at + 5, State: "ready", VpnIP: "10.42.1.8"}
		withExitDNS(t, nil, func() error {
			if err := saveExitChoice(inst.dir(), later); err != nil {
				t.Error(err)
			}
			inst.exitTrial.chosen("n8")
			return dead
		})
		check(t, inst, later, true, false)
	})
	t.Run("the server's clock on it meanwhile: the same choice", func(t *testing.T) {
		inst := setup(t, chosen)
		withExitDNS(t, nil, func() error {
			back := chosen
			back.SetAt = at - 5000
			if err := saveExitChoice(inst.dir(), back); err != nil {
				t.Error(err)
			}
			return dead
		})
		tryExit(inst)
		if got := loadExitChoice(inst.dir()); got.Via != "" {
			t.Errorf("a dead exit stayed: %+v", got)
		}
	})
	t.Run("the network closed while it was tried: it stands", func(t *testing.T) {
		inst := setup(t, chosen)
		ctx, cancel := context.WithCancel(context.Background())
		inst.runCtx = ctx
		withExitDNS(t, nil, func() error { cancel(); return dead })
		check(t, inst, chosen, true, false)
	})
	t.Run("the network restarted while it was tried: tried again", func(t *testing.T) {
		inst := setup(t, chosen)
		withExitDNS(t, nil, func() error { inst.svc = &kernelTunMeshService{}; return dead })
		check(t, inst, chosen, true, false)
	})
	t.Run("blocked on purpose: not tried, then or later", func(t *testing.T) {
		off := chosen
		off.State = "offline"
		inst := setup(t, off)
		withExitDNS(t, dead, func() error { return dead })
		check(t, inst, off, false, false)
	})
	t.Run("not in effect yet: still due", func(t *testing.T) {
		inst := setup(t, chosen)
		inst.exitRt.dns = netip.Addr{}
		withExitDNS(t, dead, func() error { return dead })
		check(t, inst, chosen, true, false)
	})
}

// A choice from the dashboard is tried, and the status says why it went. The
// same exit in a later answer is not a new choice, not even when the server
// put its own clock on it.
func TestApplyExitAnswer_TriesOnlyANewChoice(t *testing.T) {
	asked := make(chan struct{}, 4)
	withExitDNS(t, nil, func() error { asked <- struct{}{}; return errors.New("no name resolved") })
	ready := func(at int64) *exitAnswerMsg {
		return &exitAnswerMsg{Use: &exitUseMsg{Via: "n7", SetAt: at, State: "ready", VpnIP: "10.42.1.7"}}
	}
	inst := exitTestInstance(t, "home", nil)
	inst.exitRt.dns = netip.MustParseAddr("10.42.1.7")

	applyExitAnswer(inst, ready(50), 0, false)
	<-asked
	deadline := time.Now().Add(5 * time.Second)
	st := exitNodeStatus(inst.dir(), inst)
	for (st.Via != "" || st.Error == "") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		st = exitNodeStatus(inst.dir(), inst)
	}
	if st.Via != "" || !strings.Contains(st.Error, "no name resolved") {
		t.Fatalf("status %+v", st)
	}

	// The next answer echoes the empty choice: the reason stays.
	undone := loadExitChoice(inst.dir())
	applyExitAnswer(inst, &exitAnswerMsg{Use: &exitUseMsg{SetAt: undone.SetAt - 5}}, undone.SetAt, false)
	if st := exitNodeStatus(inst.dir(), inst); st.Error == "" {
		t.Error("the answer to the undo wiped the reason")
	}

	// One that stood already, its time set back to the server's.
	standing := exitTestInstance(t, "work", nil)
	standing.exitRt.dns = netip.MustParseAddr("10.42.1.7")
	if err := saveExitChoice(standing.dir(), exitChoice{Via: "n7", SetAt: 60, State: "ready", VpnIP: "10.42.1.7"}); err != nil {
		t.Fatal(err)
	}
	applyExitAnswer(standing, ready(55), 60, false)
	select {
	case <-asked:
		t.Fatal("an exit that stood was tried")
	case <-time.After(50 * time.Millisecond):
	}
}

// The refusal comes before anything is saved, on this network and on the one
// whose exit is in use.
func TestLocalAPI_ExitNode_RefusedByAnotherVPNsDNS(t *testing.T) {
	withExitDNS(t, errors.New("Tailscale answers"), func() error { return nil })
	srv, _, _ := newTestLocalAPIServer(t, nil, nil)
	prev := configDir
	configDir = srv.configDir()
	t.Cleanup(func() { configDir = prev })
	for i, n := range []string{"home", "work"} {
		if err := srv.enrolls().Add(&Enrollment{Name: n, Endpoint: "https://x", NodeID: n, ListenPort: 4242 + i}); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(enrollmentDir(srv.configDir(), n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	dir, workDir := enrollmentDir(srv.configDir(), "home"), enrollmentDir(srv.configDir(), "work")
	inUse := exitChoice{Via: "w1", SetAt: 1, State: "ready", VpnIP: "10.9.0.2"}
	if err := saveExitChoice(workDir, inUse); err != nil {
		t.Fatal(err)
	}
	inst := exitTestInstance(t, "home", map[string]peerInfoEntry{"10.42.1.7": {Name: "alpha", NodeID: "n7", Exit: "ready"}})
	inst.customDir = dir
	inst.svc = &kernelTunMeshService{}
	srv.instances().add(inst)
	h := localAuthMiddleware(srv.token, srv.routes())
	rec, out := authedReq(t, h, "POST", "/local/exit-node", []byte(`{"enrollment":"home","via":"n7"}`))
	if msg, _ := out["error"].(string); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(msg, "Tailscale answers") {
		t.Fatalf("%d %v", rec.Code, out)
	}
	if c := loadExitChoice(dir); c != (exitChoice{}) {
		t.Errorf("saved %+v", c)
	}
	if c := loadExitChoice(workDir); c != inUse {
		t.Errorf("work lost its exit: %+v", c)
	}
}

// What the one who chose an exit is told.
func TestTryChosen(t *testing.T) {
	setup := func() (*meshInstance, uint64) {
		inst := exitTestInstance(t, "home", nil)
		if err := saveExitChoice(inst.dir(), exitChoice{Via: "n7", SetAt: 1, State: "ready", VpnIP: "10.42.1.7"}); err != nil {
			t.Fatal(err)
		}
		inst.exitRt.dns = netip.MustParseAddr("10.42.1.7")
		inst.exitTrial.chosen("n7")
		gen, _, _ := inst.exitTrial.state()
		return inst, gen
	}
	inst, gen := setup()
	withExitDNS(t, nil, func() error { return nil })
	if err := tryChosen(inst, gen); err != nil {
		t.Errorf("it stands: %v", err)
	}
	inst, gen = setup()
	withExitDNS(t, nil, func() error { return errors.New("no name resolved") })
	if err := tryChosen(inst, gen); !errors.Is(err, errExitUndone) || exitNodeStatus(inst.dir(), inst).Error != "" {
		t.Errorf("undone: %v; and the status repeats it: %q", err, exitNodeStatus(inst.dir(), inst).Error)
	}
	inst, gen = setup()
	withExitDNS(t, nil, func() error { inst.exitTrial.chosen(""); return errors.New("no name resolved") })
	if err := tryChosen(inst, gen); err == nil {
		t.Error("a choice replaced while it was tried is reported as applied")
	}
}
