package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// withExitConfigDir points the package's configDir at a temporary one, as
// exitChosen reads it.
func withExitConfigDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := configDir
	configDir = dir
	t.Cleanup(func() { configDir = prev })
	return dir
}

func TestExitChoice_FileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if got := loadExitChoice(dir); got != (exitChoice{}) {
		t.Fatalf("no file: got %+v, want zero", got)
	}
	want := exitChoice{Offer: true, Via: "n2", SetAt: 1700000000000, State: "ready", VpnIP: "10.42.1.7", Name: "box"}
	if err := saveExitChoice(dir, want); err != nil {
		t.Fatal(err)
	}
	if got := loadExitChoice(dir); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if err := os.WriteFile(filepath.Join(dir, exitFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadExitChoice(dir); got != (exitChoice{}) {
		t.Fatalf("broken file: got %+v, want zero", got)
	}
}

func TestAdoptExit(t *testing.T) {
	local := exitChoice{Via: "n2", SetAt: 200, State: "ready", VpnIP: "10.42.1.7", Name: "box"}
	cases := []struct {
		name       string
		local      exitChoice
		reported   int64
		answer     exitAnswerMsg
		want       exitChoice
		wantResend bool
	}{
		{
			name:     "a choice made after the heartbeat left is kept, and sent again",
			local:    exitChoice{Via: "n3", SetAt: 300},
			reported: 200,
			answer:   exitAnswerMsg{Offer: false, Use: &exitUseMsg{Via: "n2", SetAt: 200, State: "ready", VpnIP: "10.42.1.7", Name: "box"}},
			want:     exitChoice{Via: "n3", SetAt: 300}, wantResend: true,
		},
		{
			name:     "the server's state and address are taken",
			local:    local,
			reported: 200,
			answer:   exitAnswerMsg{Use: &exitUseMsg{Via: "n2", SetAt: 200, State: "offline"}},
			want:     exitChoice{Via: "n2", SetAt: 200, State: "offline", VpnIP: "10.42.1.7"},
		},
		{
			name:     "another exit chosen in the dashboard: the old address goes",
			local:    local,
			reported: 200,
			answer:   exitAnswerMsg{Use: &exitUseMsg{Via: "n4", SetAt: 250, State: "offline", Name: "other"}},
			want:     exitChoice{Via: "n4", SetAt: 250, State: "offline", Name: "other"},
		},
		{
			name:     "no use in the answer: no choice, the offer stays",
			local:    local,
			reported: 200,
			answer:   exitAnswerMsg{Offer: true},
			want:     exitChoice{Offer: true},
		},
		{
			name:     "the choice cleared in the dashboard",
			local:    local,
			reported: 200,
			answer:   exitAnswerMsg{Use: &exitUseMsg{Via: "", SetAt: 260, State: "none"}},
			want:     exitChoice{SetAt: 260},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, resend := adoptExit(c.local, c.reported, c.answer)
			if got != c.want || resend != c.wantResend {
				t.Fatalf("got %+v resend=%v, want %+v resend=%v", got, resend, c.want, c.wantResend)
			}
		})
	}
}

func TestPlanExit_Serve(t *testing.T) {
	ok := exitEnv{GOOS: "linux", Kernel: true, NATTool: true}
	cases := []struct {
		name   string
		env    exitEnv
		offer  bool
		serve  bool
		reason string
	}{
		{"not offered", ok, false, false, ""},
		{"offered", ok, true, true, ""},
		{"offered on macOS", exitEnv{GOOS: "darwin", Kernel: true, NATTool: true}, true, true, ""},
		{"block incoming", exitEnv{GOOS: "linux", Kernel: true, NATTool: true, Blocked: true}, true, false, "incoming-blocked"},
		{"windows", exitEnv{GOOS: "windows", Kernel: true, NATTool: true}, true, false, "windows"},
		{"another system", exitEnv{GOOS: "freebsd", Kernel: true, NATTool: true}, true, false, "other"},
		{"userspace", exitEnv{GOOS: "linux", NATTool: true}, true, false, "userspace"},
		{"no iptables", exitEnv{GOOS: "linux", Kernel: true}, true, false, "no-nat-tool"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := planExit(exitChoice{Offer: c.offer}, c.env)
			if p.Serve != c.serve || p.Reason != c.reason || p.Use {
				t.Fatalf("got %+v, want serve=%v reason=%q", p, c.serve, c.reason)
			}
		})
	}
}

func TestPlanExit_Use(t *testing.T) {
	linux := exitEnv{GOOS: "linux", Kernel: true}
	via := netip.MustParseAddr("10.42.1.7")
	cases := []struct {
		name  string
		c     exitChoice
		env   exitEnv
		use   bool
		via   netip.Addr
		err   bool
		state string
	}{
		{"none chosen", exitChoice{}, linux, false, netip.Addr{}, false, "none"},
		{"ready", exitChoice{Via: "n2", VpnIP: "10.42.1.7", State: "ready"}, linux, true, via, false, "ready"},
		{"offline keeps the address", exitChoice{Via: "n2", VpnIP: "10.42.1.7", State: "offline"}, linux, true, via, false, "ready"},
		{"gone blocks", exitChoice{Via: "n2", VpnIP: "10.42.1.7", State: "gone"}, linux, true, netip.Addr{}, false, "blocked"},
		{"address unknown blocks", exitChoice{Via: "n2", State: "ready"}, linux, true, netip.Addr{}, false, "blocked"},
		{"an IPv6 address blocks", exitChoice{Via: "n2", VpnIP: "fd00::7", State: "ready"}, linux, true, netip.Addr{}, false, "blocked"},
		{"macOS", exitChoice{Via: "n2", VpnIP: "10.42.1.7"}, exitEnv{GOOS: "darwin", Kernel: true}, true, via, false, "ready"},
		{"windows refuses", exitChoice{Via: "n2", VpnIP: "10.42.1.7"}, exitEnv{GOOS: "windows", Kernel: true}, false, netip.Addr{}, true, "none"},
		{"userspace refuses", exitChoice{Via: "n2", VpnIP: "10.42.1.7"}, exitEnv{GOOS: "linux"}, false, netip.Addr{}, true, "none"},
		{"an exit itself refuses", exitChoice{Offer: true, Via: "n2", VpnIP: "10.42.1.7"}, linux, false, netip.Addr{}, true, "none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := planExit(c.c, c.env)
			if p.Use != c.use || p.Via != c.via || (p.Err != "") != c.err || p.useState() != c.state {
				t.Fatalf("got %+v state=%s, want use=%v via=%v err=%v state=%s", p, p.useState(), c.use, c.via, c.err, c.state)
			}
		})
	}
}

func TestExitPlan_Overlay(t *testing.T) {
	via := netip.MustParseAddr("10.42.1.7")
	p := exitPlan{Use: true, Via: via}
	if o := p.overlay("linux"); o.Via != via || o.Mark != exitMark || o.Serve {
		t.Fatalf("linux: %+v", o)
	}
	if o := p.overlay("darwin"); o.Via != via || o.Mark != 0 {
		t.Fatalf("darwin: %+v", o)
	}
	if o := (exitPlan{Serve: true}).overlay("linux"); !o.Serve || o.Via.IsValid() || o.Mark != 0 {
		t.Fatalf("serve: %+v", o)
	}
	// Blocked: no route through the exit, but Linux still marks.
	if o := (exitPlan{Use: true}).overlay("linux"); o.Via.IsValid() || o.Mark != exitMark {
		t.Fatalf("blocked: %+v", o)
	}
}

// TestExitOverlayOfPlan_MarksEveryNetwork: on Linux, while one network
// uses an exit, the others' Nebula marks its packets too.
func TestExitOverlayOfPlan_MarksEveryNetwork(t *testing.T) {
	root := withExitConfigDir(t)
	if o := exitOverlayOfPlan(exitPlan{}); o.Mark != 0 {
		t.Fatalf("no exit chosen: %+v", o)
	}
	other := filepath.Join(root, "work")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveExitChoice(other, exitChoice{Via: "n2"}); err != nil {
		t.Fatal(err)
	}
	if !exitChosen("") || exitChosen("work") {
		t.Fatalf("exitChosen: any=%v skip work=%v", exitChosen(""), exitChosen("work"))
	}
	o := exitOverlayOfPlan(exitPlan{})
	want := 0
	if runtime.GOOS == "linux" {
		want = exitMark
	}
	if o.Mark != want || o.Via.IsValid() {
		t.Fatalf("another network chose an exit: %+v, want mark %d", o, want)
	}
}

func TestExitUseOwnership(t *testing.T) {
	a := testInstance(t, "a", t.TempDir())
	b := testInstance(t, "b", t.TempDir())
	t.Cleanup(func() { releaseExitUse(a); releaseExitUse(b) })
	if exitInUse() {
		t.Fatal("in use before any claim")
	}
	if err := claimExitUse(a); err != nil {
		t.Fatal(err)
	}
	if err := claimExitUse(a); err != nil {
		t.Fatalf("a claims again: %v", err)
	}
	if err := claimExitUse(b); err == nil {
		t.Fatal("b claimed while a uses an exit")
	}
	if releaseExitUse(b) {
		t.Fatal("b released a's claim")
	}
	if !releaseExitUse(a) || exitInUse() {
		t.Fatal("a's release")
	}
	if err := claimExitUse(b); err != nil {
		t.Fatalf("b after a: %v", err)
	}
}

// exitTestInstance is a network that does not run, whose last heartbeat
// named the peers in info.
func exitTestInstance(t *testing.T, name string, info map[string]peerInfoEntry) *meshInstance {
	t.Helper()
	inst := testInstance(t, name, t.TempDir())
	updatePeerInfoCache(inst, info)
	return inst
}

func TestExitReport(t *testing.T) {
	inst := exitTestInstance(t, "home", nil)
	r, at := exitReport(inst)
	if r["serving"] != false || at != 0 || r["use"] != nil {
		t.Fatalf("nothing chosen: %v %d", r, at)
	}
	// Offered, on a network without a system interface (it does not run).
	if err := saveExitChoice(inst.dir(), exitChoice{Offer: true}); err != nil {
		t.Fatal(err)
	}
	if r, _ := exitReport(inst); r["reason"] != "userspace" && r["reason"] != "windows" && r["reason"] != "other" {
		t.Fatalf("offered, not running: %v", r)
	}
	if err := saveExitChoice(inst.dir(), exitChoice{Via: "n2", SetAt: 42, VpnIP: "10.42.1.7"}); err != nil {
		t.Fatal(err)
	}
	r, at = exitReport(inst)
	use, _ := r["use"].(map[string]any)
	if at != 42 || use["via"] != "n2" || use["setAt"] != int64(42) || use["state"] != "none" {
		t.Fatalf("chosen, not used here: %v %d", r, at)
	}
	if _, err := json.Marshal(r); err != nil {
		t.Fatal(err)
	}
}

func TestExitNodeStatus_Choices(t *testing.T) {
	inst := exitTestInstance(t, "home", map[string]peerInfoEntry{
		"10.42.1.9": {Name: "zeta", NodeID: "n9", Exit: "offline"},
		"10.42.1.7": {Name: "alpha", NodeID: "n7", Exit: "ready"},
		"10.42.1.8": {Name: "plain", NodeID: "n8"},
	})
	st := exitNodeStatus(inst.dir(), inst)
	if len(st.Choices) != 2 || st.Choices[0] != (ExitChoice{NodeID: "n7", Name: "alpha", State: "ready"}) ||
		st.Choices[1] != (ExitChoice{NodeID: "n9", Name: "zeta", State: "offline"}) {
		t.Fatalf("choices: %+v", st.Choices)
	}
	if st.Via != "" || st.State != "" || st.Offered {
		t.Fatalf("status: %+v", st)
	}
	// Not running: no choices, the saved choice as it is.
	if err := saveExitChoice(inst.dir(), exitChoice{Via: "n7", State: "ready", Name: "alpha"}); err != nil {
		t.Fatal(err)
	}
	st = exitNodeStatus(inst.dir(), nil)
	if st.Via != "n7" || st.ViaName != "alpha" || st.State != "ready" || st.Choices == nil || len(st.Choices) != 0 {
		t.Fatalf("not running: %+v", st)
	}
}

func TestChooseExit(t *testing.T) {
	inst := exitTestInstance(t, "home", map[string]peerInfoEntry{
		"10.42.1.7": {Name: "alpha", NodeID: "n7", Exit: "ready"},
		"10.42.1.8": {Name: "plain", NodeID: "n8"},
	})
	dir := inst.dir()
	if err := chooseExit(dir, inst, "n8"); !errors.Is(err, errNotAnExit) {
		t.Fatalf("not an exit: %v", err)
	}
	if got := loadExitChoice(dir); got.Via != "" {
		t.Fatalf("saved a refused choice: %+v", got)
	}
	// The network does not run: saved, not applied.
	if err := chooseExit(dir, inst, "n7"); !errors.Is(err, errNotLive) {
		t.Fatalf("choose n7: %v", err)
	}
	got := loadExitChoice(dir)
	if got.Via != "n7" || got.VpnIP != "10.42.1.7" || got.Name != "alpha" || got.State != "ready" || got.SetAt == 0 {
		t.Fatalf("saved: %+v", got)
	}
	if err := chooseExit(dir, nil, ""); !errors.Is(err, errNotLive) {
		t.Fatalf("clear: %v", err)
	}
	if got2 := loadExitChoice(dir); got2.Via != "" || got2.VpnIP != "" || got2.SetAt < got.SetAt {
		t.Fatalf("cleared: %+v", got2)
	}
}

func TestLocalAPI_ExitNode(t *testing.T) {
	srv, _, _ := newTestLocalAPIServer(t, nil, nil)
	prev := configDir
	configDir = srv.configDir()
	t.Cleanup(func() { configDir = prev })
	h := localAuthMiddleware(srv.token, srv.routes())
	for _, n := range []string{"home", "work"} {
		if err := srv.enrolls().Add(&Enrollment{Name: n, Endpoint: "https://x", NodeID: "self-" + n, ListenPort: 4242}); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(enrollmentDir(srv.configDir(), n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	homeDir := enrollmentDir(srv.configDir(), "home")
	workDir := enrollmentDir(srv.configDir(), "work")
	post := func(body string) (int, map[string]any) {
		t.Helper()
		rec, out := authedReq(t, h, "POST", "/local/exit-node", []byte(body))
		return rec.Code, out
	}

	for _, c := range []struct {
		body string
		code int
	}{
		{`{"enrollment":"home"}`, http.StatusBadRequest},
		{`{"via":"n7"}`, http.StatusBadRequest},
		{`{"enrollment":"home","via":"n7","x":1}`, http.StatusBadRequest},
		{`{"enrollment":"nope","via":"n7"}`, http.StatusNotFound},
	} {
		if code, out := post(c.body); code != c.code {
			t.Fatalf("%s: %d %v, want %d", c.body, code, out, c.code)
		}
	}

	// Another network chose an exit; a choice here clears it (one exit
	// for the device). Not running: saved, not applied.
	if err := saveExitChoice(workDir, exitChoice{Via: "w1", SetAt: 1, VpnIP: "10.9.0.2"}); err != nil {
		t.Fatal(err)
	}
	// "n7" is not an exit this network named: there is no heartbeat yet.
	if code, out := post(`{"enrollment":"home","via":"n7"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown exit: %d %v", code, out)
	}
	code, out := post(`{"enrollment":"home","via":""}`)
	if code != http.StatusOK || out["applied"] != false || out["via"] != "" {
		t.Fatalf("clear: %d %v", code, out)
	}
	if loadExitChoice(workDir).Via != "w1" {
		t.Fatal("clearing home's choice cleared work's")
	}

	// The device is an exit of home: it cannot use one there.
	if err := saveExitChoice(homeDir, exitChoice{Offer: true}); err != nil {
		t.Fatal(err)
	}
	if code, out := post(`{"enrollment":"home","via":"n7"}`); code != http.StatusConflict {
		t.Fatalf("offered: %d %v", code, out)
	}

	// work's peers name an exit; choosing it on home is refused, choosing
	// one on work keeps the device to one exit.
	if err := saveExitChoice(homeDir, exitChoice{Via: "h1", SetAt: 1}); err != nil {
		t.Fatal(err)
	}
	work := exitTestInstance(t, "work", map[string]peerInfoEntry{"10.9.0.3": {Name: "w2", NodeID: "w2", Exit: "ready"}})
	work.customDir = workDir
	srv.instances().add(work)
	code, out = post(`{"enrollment":"work","via":"w2"}`)
	if code != http.StatusOK || out["applied"] != false {
		t.Fatalf("choose w2: %d %v", code, out)
	}
	if got := loadExitChoice(workDir); got.Via != "w2" || got.VpnIP != "10.9.0.3" {
		t.Fatalf("work: %+v", got)
	}
	if got := loadExitChoice(homeDir); got.Via != "" {
		t.Fatalf("home kept its exit: %+v", got)
	}

	// The status names it.
	rec, status := authedReq(t, h, "GET", "/local/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d", rec.Code)
	}
	b, _ := json.Marshal(status)
	var st struct {
		Enrollments []EnrollmentStatus `json:"enrollments"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range st.Enrollments {
		if e.Name == "work" {
			found = true
			if e.ExitNode == nil || e.ExitNode.Via != "w2" || e.ExitNode.ViaName != "w2" || len(e.ExitNode.Choices) != 1 {
				t.Fatalf("work's exit: %+v", e.ExitNode)
			}
		}
	}
	if !found {
		t.Fatalf("no work in %s", b)
	}
}
