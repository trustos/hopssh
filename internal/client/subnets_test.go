package client

import (
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

var kernelLinux = exitEnv{GOOS: "linux", Kernel: true, NATTool: true}

func TestPlanSubnets_Gateway(t *testing.T) {
	s := subnetsFile{subnetsMsg: subnetsMsg{Serve: []string{"192.168.77.9/24", "10.20.0.0/16", "192.168.77.0/24", "fd00::/64", "bad"}}}
	want := []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16"), netip.MustParsePrefix("192.168.77.0/24")}
	for _, c := range []struct {
		name   string
		env    exitEnv
		reason string
	}{
		{"linux", kernelLinux, ""},
		{"macOS", exitEnv{GOOS: "darwin", Kernel: true, NATTool: true}, ""},
		{"blocked wins", exitEnv{GOOS: "windows", Blocked: true}, "incoming-blocked"},
		{"windows", exitEnv{GOOS: "windows", Kernel: true, NATTool: true}, "windows"},
		{"other", exitEnv{GOOS: "freebsd", Kernel: true, NATTool: true}, "other"},
		{"userspace", exitEnv{GOOS: "linux", NATTool: true}, "userspace"},
		{"no iptables", exitEnv{GOOS: "linux", Kernel: true}, "no-nat-tool"},
	} {
		var p exitPlan
		planSubnets(&p, s, c.env)
		if !slices.Equal(p.Gateway, want) || p.GatewayReason != c.reason {
			t.Errorf("%s: gateway %v (%q), want %v (%q)", c.name, p.Gateway, p.GatewayReason, want, c.reason)
		}
		o := p.overlay(c.env.GOOS)
		if (len(o.Gateway) > 0) != (c.reason == "") {
			t.Errorf("%s: overlay gateway %v with reason %q", c.name, o.Gateway, c.reason)
		}
	}

	var p exitPlan
	planSubnets(&p, subnetsFile{}, kernelLinux)
	if p.Gateway != nil || p.GatewayReason != "" {
		t.Errorf("no subnets: %+v", p)
	}
	planSubnets(&p, subnetsFile{}, exitEnv{GOOS: "linux", Blocked: true})
	if p.GatewayReason != "" {
		t.Errorf("no subnets, blocked: reason %q, want none", p.GatewayReason)
	}
}

func TestPlanSubnets_Routes(t *testing.T) {
	s := subnetsFile{subnetsMsg: subnetsMsg{Routes: []subnetRouteMsg{
		{Route: "172.20.1.0/24", Via: "10.42.1.8", Name: "b"},
		{Route: "10.20.5.1/16", Via: "10.42.1.9", Name: "a"},
		{Route: "192.168.1.0/24", Via: "10.42.1.7", Name: "home"},    // this device is on 192.168.0.0/16
		{Route: "198.51.100.0/24", Via: "10.42.1.7", Name: "cp"},     // holds the control plane
		{Route: "192.0.0.0/8", Via: "10.42.1.7", Name: "wider"},      // holds the device's network: allowed
		{Route: "fd00::/64", Via: "10.42.1.7", Name: "v6"},           // not IPv4
		{Route: "10.30.0.0/16", Via: "nonsense", Name: "broken via"}, // not IPv4
	}}}
	env := kernelLinux
	env.Local = []netip.Prefix{netip.MustParsePrefix("192.168.0.0/16")}
	env.Keep = []netip.Addr{netip.MustParseAddr("198.51.100.7")}
	var p exitPlan
	planSubnets(&p, s, env)

	want := []subnetRoute{
		{Route: netip.MustParsePrefix("10.20.0.0/16"), Via: netip.MustParseAddr("10.42.1.9")},
		{Route: netip.MustParsePrefix("172.20.1.0/24"), Via: netip.MustParseAddr("10.42.1.8")},
		{Route: netip.MustParsePrefix("192.0.0.0/8"), Via: netip.MustParseAddr("10.42.1.7")},
	}
	if !reflect.DeepEqual(p.Routes, want) {
		t.Errorf("routes %v, want %v", p.Routes, want)
	}
	if len(p.Skipped) != 4 {
		t.Fatalf("skipped %q, want 4", p.Skipped)
	}
	all := strings.Join(p.Skipped, "\n")
	for _, w := range []string{"192.168.1.0/24 via 10.42.1.7 (home): this device is on 192.168.0.0/16",
		"198.51.100.0/24 via 10.42.1.7 (cp): it holds 198.51.100.7", "fd00::/64", "nonsense"} {
		if !strings.Contains(all, w) {
			t.Errorf("skipped %q: no %q", p.Skipped, w)
		}
	}
	if o := p.overlay("linux"); !reflect.DeepEqual(o.Routes, want) {
		t.Errorf("overlay routes %v", o.Routes)
	}

	// Inside the app (userspace) or on Windows: none, and the log says so.
	for _, e := range []exitEnv{{GOOS: "linux", NATTool: true}, {GOOS: "windows", Kernel: true}} {
		var q exitPlan
		planSubnets(&q, s, e)
		if q.Routes != nil || len(q.Skipped) != 1 {
			t.Errorf("%+v: routes %v, skipped %q", e, q.Routes, q.Skipped)
		}
	}
}

func TestSaveSubnetsAnswer(t *testing.T) {
	dir := t.TempDir()
	inst := newMeshInstance(&Enrollment{Name: "home", Endpoint: "https://cp.example.test:9473"})
	inst.customDir = dir
	path := filepath.Join(dir, subnetsFileName)

	saveSubnetsAnswer(inst, nil) // a server from before subnet routes
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("nil answer wrote %s", path)
	}

	m := &subnetsMsg{Serve: []string{"192.168.77.0/24"}, Routes: []subnetRouteMsg{{Route: "10.20.0.0/16", Via: "10.42.1.9", Name: "a"}}}
	saveSubnetsAnswer(inst, m)
	got := loadSubnets(dir)
	if !reflect.DeepEqual(got.subnetsMsg, *m) || got.ControlPlane != "cp.example.test" {
		t.Fatalf("saved %+v", got)
	}
	if fi, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0600 {
		t.Fatalf("subnets.json: %v %v", fi, err)
	}

	// The same answer again: the file is not written.
	old := time.Unix(1, 0)
	os.Chtimes(path, old, old)
	saveSubnetsAnswer(inst, &subnetsMsg{Serve: []string{"192.168.77.0/24"}, Routes: m.Routes})
	if fi, _ := os.Stat(path); !fi.ModTime().Equal(old) {
		t.Error("the same answer rewrote subnets.json")
	}

	// None any more: an empty file, not the old one.
	saveSubnetsAnswer(inst, &subnetsMsg{Serve: []string{}, Routes: []subnetRouteMsg{}})
	if got := loadSubnets(dir); got.Serve != nil || got.Routes != nil {
		t.Errorf("after an empty answer: %+v", got)
	}
}

func TestSubnetKeep(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "nebula.yaml"), []byte(`static_host_map:
  "10.42.1.1": ["203.0.113.5:42001", "[2001:db8::1]:42001"]
`), 0o600)
	got := subnetKeep(dir, "198.51.100.7")
	want := []netip.Addr{netip.MustParseAddr("198.51.100.7"), netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("203.0.113.5")}
	slices.SortFunc(got, netip.Addr.Compare)
	slices.SortFunc(want, netip.Addr.Compare)
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The agent's first subnet routes left routes.json and a tun.unsafe_routes
// Nebula refuses (no via); a start takes both out and nothing else.
func TestDropLegacyRoutes(t *testing.T) {
	root := withExitConfigDir(t)
	reg := &enrollmentRegistry{path: filepath.Join(root, "enrollments.json")}
	for _, name := range []string{"old", "clean"} {
		if err := reg.Add(&Enrollment{Name: name, Endpoint: "https://cp.example.test"}); err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(root, name), 0o700)
	}
	oldDir, cleanDir := filepath.Join(root, "old"), filepath.Join(root, "clean")
	os.WriteFile(filepath.Join(oldDir, "nebula.yaml"), []byte(writersTestYAMLRoutes), 0o600)
	os.WriteFile(filepath.Join(oldDir, "routes.json"), []byte(`["10.9.0.0/16"]`), 0o600)
	os.WriteFile(filepath.Join(cleanDir, "nebula.yaml"), []byte(writersTestYAML), 0o600)
	old := time.Unix(1, 0)
	os.Chtimes(filepath.Join(cleanDir, "nebula.yaml"), old, old)

	dropLegacyRoutes(reg)

	if _, err := os.Stat(filepath.Join(oldDir, "routes.json")); !os.IsNotExist(err) {
		t.Error("routes.json left")
	}
	cfg := readYAMLMap(t, filepath.Join(oldDir, "nebula.yaml"))
	tun, _ := cfg["tun"].(map[string]any)
	if _, ok := tun["unsafe_routes"]; ok || tun["user"] != true {
		t.Errorf("tun = %v, want user: true and no unsafe_routes", tun)
	}
	plain := readYAMLMap(t, filepath.Join(cleanDir, "nebula.yaml"))
	delete(plain, "tun")
	delete(cfg, "tun")
	if !reflect.DeepEqual(plain, cfg) {
		t.Errorf("more than the routes changed:\n%v\n%v", cfg, plain)
	}
	if fi, _ := os.Stat(filepath.Join(cleanDir, "nebula.yaml")); !fi.ModTime().Equal(old) {
		t.Error("a nebula.yaml without routes was rewritten")
	}
}
