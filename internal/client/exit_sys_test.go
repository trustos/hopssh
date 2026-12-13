package client

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests of the command builders and parsers of exit_sys.go, of exitRun and
// exitRunAll (exit_host.go) and of inMeshDomain (exit_dns.go). The table and
// mark numbers are written out, so that a changed constant fails here.

// joinCmds renders each argument list as one command line; no commands is
// nil.
func joinCmds(cmds [][]string) []string {
	var out []string
	for _, c := range cmds {
		out = append(out, strings.Join(c, " "))
	}
	return out
}

// exitCall is one command that exitExec was asked to run.
type exitCall struct {
	input    string
	argv     []string
	deadline time.Time // zero when the context has none
}

// stubExitExec replaces exitExec until the test ends. reply answers each
// command; a nil reply makes every command succeed with no output. The
// returned slice holds the commands run so far.
func stubExitExec(t *testing.T, reply func(argv []string) ([]byte, error)) *[]exitCall {
	t.Helper()
	var calls []exitCall
	orig := exitExec
	exitExec = func(ctx context.Context, input string, name string, args ...string) ([]byte, error) {
		argv := append([]string{name}, args...)
		c := exitCall{input: input, argv: argv}
		if dl, ok := ctx.Deadline(); ok {
			c.deadline = dl
		}
		calls = append(calls, c)
		if reply == nil {
			return nil, nil
		}
		return reply(argv)
	}
	t.Cleanup(func() { exitExec = orig })
	return &calls
}

func TestLinuxUseRoutes(t *testing.T) {
	unreachable := []string{
		"ip -4 route replace unreachable default metric 4294967295 table 4873",
		"ip -6 route replace unreachable default metric 4294967295 table 4873",
	}
	tests := []struct {
		name  string
		ready bool
		want  []string
	}{
		{"ready: the default goes through the interface", true, append(append([]string{}, unreachable...),
			"ip -4 route replace default dev hop0 table 4873")},
		{"not ready: the default is removed, the backstop stays", false, append(append([]string{}, unreachable...),
			"ip -4 route del default dev hop0 table 4873")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := joinCmds(linuxUseRoutes("hop0", tc.ready)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestLinuxUseRules(t *testing.T) {
	const (
		add4870 = "ip -4 rule add priority 4870 table main suppress_prefixlength 0"
		add4871 = "ip -4 rule add priority 4871 not fwmark 0x4873 table 4873"
		add6870 = "ip -6 rule add priority 4870 table main suppress_prefixlength 0"
		add6871 = "ip -6 rule add priority 4871 not fwmark 0x4873 table 4873"
	)
	// `ip rule show` output: a plain node, then one with the exit's rules.
	plain := "0:\tfrom all lookup local\n32766:\tfrom all lookup main\n32767:\tfrom all lookup default"
	suppressed := "0:\tfrom all lookup local\n4870:\tfrom all lookup main suppress_prefixlength 0\n32766:\tfrom all lookup main"
	tests := []struct {
		name, family, shown string
		want                []string
	}{
		{"none listed", "-4", plain, []string{add4870, add4871}},
		{"4870 listed", "-4", suppressed, []string{add4871}},
		{"4871 listed", "-4", plain + "\n4871:\tnot from all fwmark 0x4873 lookup 4873", []string{add4870}},
		{"both listed", "-4", suppressed + "\n4871:\tnot from all fwmark 0x4873 lookup 4873", nil},
		{"family -6", "-6", plain, []string{add6870, add6871}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := joinCmds(linuxUseRules(tc.family, tc.shown)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestRuleShown(t *testing.T) {
	shown := "0:\tfrom all lookup local\n4870:\tfrom all lookup main suppress_prefixlength 0\n32766:\tfrom all lookup main"
	tests := []struct {
		name  string
		shown string
		prio  int
		want  bool
	}{
		{"listed", shown, 4870, true},
		{"not listed", shown, 4871, false},
		{"first line", shown, 0, true},
		{"longer priority is not the shorter", "48700:\tfrom all lookup main", 4870, false},
		{"shorter priority is not the longer", "4870:\tfrom all lookup main", 487, false},
		{"leading space", "  4871:\tnot from all fwmark 0x4873 lookup 4873", 4871, true},
		{"empty output", "", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ruleShown(tc.shown, tc.prio); got != tc.want {
				t.Errorf("ruleShown(%q, %d) = %v, want %v", tc.shown, tc.prio, got, tc.want)
			}
		})
	}
}

func TestLinuxUseDown(t *testing.T) {
	// The rules go first, so that nothing is sent to the table while it
	// empties. A flush leaves an IPv6 unreachable route (iproute2 6.10, seen
	// in the netlab), so those go by name.
	want := []string{
		"ip -4 rule del priority 4871",
		"ip -4 rule del priority 4870",
		"ip -6 rule del priority 4871",
		"ip -6 rule del priority 4870",
		"ip -4 route flush table 4873",
		"ip -4 route del unreachable default metric 4294967295 table 4873",
		"ip -6 route flush table 4873",
		"ip -6 route del unreachable default metric 4294967295 table 4873",
	}
	if got := joinCmds(linuxUseDown()); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestLinuxUseDNS(t *testing.T) {
	via := netip.MustParseAddr("10.42.0.1")
	tests := []struct {
		name, domain string
		want         []string
	}{
		{"no mesh domain", "", []string{
			"resolvectl dns hop0 10.42.0.1",
			"resolvectl domain hop0 ~.",
			"resolvectl default-route hop0 yes",
		}},
		{"with the mesh domain", "hop.internal", []string{
			"resolvectl dns hop0 10.42.0.1",
			"resolvectl domain hop0 ~. ~hop.internal",
			"resolvectl default-route hop0 yes",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := joinCmds(linuxUseDNS("hop0", via, tc.domain)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestLinuxServeRules(t *testing.T) {
	var cmds [][]string
	for _, r := range linuxServeRules("hop0", netip.MustParsePrefix("10.42.1.7/24")) {
		cmds = append(cmds, iptablesCmd("-A", r))
	}
	want := []string{
		"iptables -t nat -A HOPSSH-NAT -s 10.42.1.0/24 ! -o hop0 -j MASQUERADE",
		"iptables -t filter -A HOPSSH-FWD -i hop0 ! -o hop0 -s 10.42.1.0/24 -j ACCEPT",
		"iptables -t filter -A HOPSSH-FWD -o hop0 -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT",
	}
	if got := joinCmds(cmds); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestLinuxServeRulesMasksPrefix(t *testing.T) {
	tests := []struct{ vpn, masked string }{
		{"10.42.1.7/24", "10.42.1.0/24"},
		{"10.43.200.9/16", "10.43.0.0/16"},
		{"10.44.0.1/32", "10.44.0.1/32"},
	}
	for _, tc := range tests {
		t.Run(tc.vpn, func(t *testing.T) {
			rules := linuxServeRules("hop0", netip.MustParsePrefix(tc.vpn))
			// The masquerade rule names the network, not the device's address.
			want := []string{"-t", "nat", "HOPSSH-NAT", "-s", tc.masked, "!", "-o", "hop0", "-j", "MASQUERADE"}
			if !reflect.DeepEqual(rules[0], want) {
				t.Errorf("got %q\nwant %q", rules[0], want)
			}
		})
	}
}

func TestIptablesCmdPutsActionAfterTable(t *testing.T) {
	rule := []string{"-t", "nat", "HOPSSH-NAT", "-s", "10.42.1.0/24", "-j", "MASQUERADE"}
	orig := append([]string{}, rule...)
	for _, action := range []string{"-A", "-C", "-D", "-I"} {
		want := []string{"iptables", "-t", "nat", action, "HOPSSH-NAT", "-s", "10.42.1.0/24", "-j", "MASQUERADE"}
		if got := iptablesCmd(action, rule); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q\nwant %q", action, got, want)
		}
	}
	if !reflect.DeepEqual(rule, orig) {
		t.Errorf("the rule was changed: %q, was %q", rule, orig)
	}
}

func TestDarwinRejectAddDel(t *testing.T) {
	wantAdd := []string{
		"route -n add -net 0.0.0.0/1 127.0.0.1 -reject",
		"route -n add -net 128.0.0.0/1 127.0.0.1 -reject",
		"route -n add -inet6 -net ::/1 ::1 -reject",
		"route -n add -inet6 -net 8000::/1 ::1 -reject",
	}
	wantDel := []string{
		"route -n delete -net 0.0.0.0/1",
		"route -n delete -net 128.0.0.0/1",
		"route -n delete -inet6 -net ::/1",
		"route -n delete -inet6 -net 8000::/1",
	}
	if got := joinCmds(darwinRejectAdd()); !reflect.DeepEqual(got, wantAdd) {
		t.Errorf("add: got %q\nwant %q", got, wantAdd)
	}
	if got := joinCmds(darwinRejectDel()); !reflect.DeepEqual(got, wantDel) {
		t.Errorf("del: got %q\nwant %q", got, wantDel)
	}
}

func TestDarwinQuartersAddDel(t *testing.T) {
	wantAdd := []string{
		"route -n add -net 0.0.0.0/2 -interface utun5",
		"route -n add -net 64.0.0.0/2 -interface utun5",
		"route -n add -net 128.0.0.0/2 -interface utun5",
		"route -n add -net 192.0.0.0/2 -interface utun5",
	}
	wantDel := []string{
		"route -n delete -net 0.0.0.0/2",
		"route -n delete -net 64.0.0.0/2",
		"route -n delete -net 128.0.0.0/2",
		"route -n delete -net 192.0.0.0/2",
	}
	if got := joinCmds(darwinQuartersAdd("utun5")); !reflect.DeepEqual(got, wantAdd) {
		t.Errorf("add: got %q\nwant %q", got, wantAdd)
	}
	if got := joinCmds(darwinQuartersDel()); !reflect.DeepEqual(got, wantDel) {
		t.Errorf("del: got %q\nwant %q", got, wantDel)
	}
}

func TestDarwinNATRules(t *testing.T) {
	nats := []serveNAT{
		{VPN: netip.MustParsePrefix("10.42.1.7/24"), Phys: "en0"},
		{VPN: netip.MustParsePrefix("10.43.0.0/16"), Phys: "en0"},
	}
	want := "nat on en0 inet from 10.42.1.0/24 to ! 10.42.1.0/24 -> (en0)\n" +
		"nat on en0 inet from 10.43.0.0/16 to ! 10.43.0.0/16 -> (en0)\n"
	if got := darwinNATRules(nats); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if got := darwinNATRules(nil); got != "" {
		t.Errorf("no networks: got %q, want none", got)
	}

	// A gateway: its subnets by their own interfaces, and no rule for the
	// internet when it is no exit.
	gw := []serveNAT{{VPN: netip.MustParsePrefix("10.42.1.7/24"), Subnets: []subnetNAT{
		{Route: netip.MustParsePrefix("192.168.77.9/24"), Ifc: "en1"},
		{Route: netip.MustParsePrefix("172.20.0.0/16"), Ifc: "bridge100"},
	}}}
	want = "nat on en1 inet from 10.42.1.0/24 to 192.168.77.0/24 -> (en1)\n" +
		"nat on bridge100 inet from 10.42.1.0/24 to 172.20.0.0/16 -> (bridge100)\n"
	if got := darwinNATRules(gw); got != want {
		t.Errorf("gateway: got %q\nwant %q", got, want)
	}
}

// TestSubnetNATFor: a gateway's subnets each take their own interface, and one
// whose interface cannot be found is left out instead of stopping the rest —
// the fault where a single unroutable range took the node's exit down with it.
func TestSubnetNATFor(t *testing.T) {
	subnets := []netip.Prefix{
		netip.MustParsePrefix("192.168.77.0/24"),
		netip.MustParsePrefix("172.20.0.0/16"),
		netip.MustParsePrefix("10.99.0.0/24"),
	}
	// en1 and bridge100 have routes to the first two; the third has none.
	resolve := func(host string) (string, error) {
		switch {
		case strings.HasPrefix(host, "192.168.77."):
			return "en1", nil
		case strings.HasPrefix(host, "172.20."):
			return "bridge100", nil
		default:
			return "", errors.New("no route")
		}
	}
	nats, skipped := subnetNATFor(subnets, resolve)
	want := []subnetNAT{
		{Route: netip.MustParsePrefix("192.168.77.0/24"), Ifc: "en1"},
		{Route: netip.MustParsePrefix("172.20.0.0/16"), Ifc: "bridge100"},
	}
	if !reflect.DeepEqual(nats, want) {
		t.Errorf("entries: got %v, want %v", nats, want)
	}
	if len(skipped) != 1 || skipped[0] != subnets[2] {
		t.Errorf("skipped: got %v, want [%s]", skipped, subnets[2])
	}
}

func TestParsePFToken(t *testing.T) {
	tests := []struct{ name, out, want string }{
		{"real output", "No ALTQ support in kernel\nALTQ related functions disabled\npf enabled\nToken : 13837203427347839235\n",
			"13837203427347839235"},
		{"no token line", "pf enabled\n", ""},
		{"empty", "", ""},
		{"no spaces around the colon", "Token:42\n", "42"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parsePFToken(tc.out); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseNetworkServices(t *testing.T) {
	const note = "An asterisk (*) denotes that a network service is disabled.\n"
	tests := []struct {
		name, out string
		want      []string
	}{
		{"real output", note + "Wi-Fi\n*Thunderbolt Bridge\nThunderbolt Ethernet\niPhone USB\n",
			[]string{"Wi-Fi", "Thunderbolt Ethernet", "iPhone USB"}},
		{"no note: the first service is kept", "Wi-Fi\n*iPhone USB\n", []string{"Wi-Fi"}},
		{"blank lines and padding", note + "\n  Wi-Fi  \n\n", []string{"Wi-Fi"}},
		{"nothing", "", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseNetworkServices(tc.out); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestParseDNSServers(t *testing.T) {
	tests := []struct {
		name, out string
		want      []string
	}{
		{"none set", "There aren't any DNS Servers set on Wi-Fi.\n", []string{"Empty"}},
		{"empty output", "", []string{"Empty"}},
		{"IPv4 list", "1.1.1.1\n8.8.8.8\n", []string{"1.1.1.1", "8.8.8.8"}},
		{"IPv6 with padding", "  2606:4700:4700::1111 \n", []string{"2606:4700:4700::1111"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseDNSServers(tc.out); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestExitRunPassesInputAndArgs(t *testing.T) {
	calls := stubExitExec(t, func(argv []string) ([]byte, error) { return []byte("ok\n"), nil })
	const rules = "nat on en0 inet from 10.42.1.0/24 to ! 10.42.1.0/24 -> (en0)\n"
	out, err := exitRun(rules, "pfctl", "-a", "com.apple/hopssh-exit", "-f", "-")
	if err != nil || out != "ok\n" {
		t.Fatalf("exitRun = %q, %v; want %q, nil", out, err, "ok\n")
	}
	if got := (*calls)[0]; got.input != rules ||
		!reflect.DeepEqual(got.argv, []string{"pfctl", "-a", "com.apple/hopssh-exit", "-f", "-"}) {
		t.Errorf("pfctl call: input %q argv %q", got.input, got.argv)
	}
	// No input stays "", and an argument with a space stays one argument.
	if _, err := exitRun("", "networksetup", "-getdnsservers", "Wi-Fi 2"); err != nil {
		t.Fatal(err)
	}
	if got := (*calls)[1]; got.input != "" ||
		!reflect.DeepEqual(got.argv, []string{"networksetup", "-getdnsservers", "Wi-Fi 2"}) {
		t.Errorf("networksetup call: input %q argv %q", got.input, got.argv)
	}
}

func TestExitRunErrorIncludesOutput(t *testing.T) {
	stubExitExec(t, func(argv []string) ([]byte, error) {
		return []byte("  route: bad address\n"), errors.New("exit status 1")
	})
	out, err := exitRun("", "route", "-n", "add", "-net", "0.0.0.0/1", "127.0.0.1", "-reject")
	const want = "route -n add -net 0.0.0.0/1 127.0.0.1 -reject: exit status 1: route: bad address"
	if err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
	if out != "  route: bad address\n" {
		t.Errorf("output = %q, want the command's output as it was", out)
	}
}

func TestExitRunTimeout(t *testing.T) {
	calls := stubExitExec(t, nil)
	start := time.Now()
	if _, err := exitRun("", "ip", "-4", "rule", "show"); err != nil {
		t.Fatal(err)
	}
	dl := (*calls)[0].deadline
	if dl.IsZero() {
		t.Fatal("the command has no deadline")
	}
	if d := dl.Sub(start); d < 9*time.Second || d > 11*time.Second {
		t.Errorf("deadline is %v after the start, want about 10 s", d)
	}
}

func TestExitRunAllContinuesAfterError(t *testing.T) {
	cmds := [][]string{
		{"ip", "-4", "rule", "del", "priority", "4871"},
		{"ip", "-4", "route", "flush", "table", "4873"},
		{"ip", "-4", "rule", "del", "priority", "4870"},
		{"ip", "-4", "rule", "add", "priority", "4870"},
	}
	t.Run("errors are joined and every command runs", func(t *testing.T) {
		calls := stubExitExec(t, func(argv []string) ([]byte, error) {
			if argv[3] == "del" {
				return []byte("RTNETLINK answers: No such file or directory\n"), errors.New("exit status 2")
			}
			return nil, nil
		})
		err := exitRunAll(cmds)
		if len(*calls) != len(cmds) {
			t.Errorf("ran %d commands, want all %d", len(*calls), len(cmds))
		}
		const want = "ip -4 rule del priority 4871: exit status 2: RTNETLINK answers: No such file or directory; " +
			"ip -4 rule del priority 4870: exit status 2: RTNETLINK answers: No such file or directory"
		if err == nil || err.Error() != want {
			t.Errorf("error = %v, want %q", err, want)
		}
	})
	t.Run("no failure is no error", func(t *testing.T) {
		stubExitExec(t, nil)
		if err := exitRunAll(cmds); err != nil {
			t.Errorf("error = %v, want nil", err)
		}
	})
}

func TestInMeshDomain(t *testing.T) {
	tests := []struct {
		name, query, domain string
		want                bool
	}{
		{"apex", "hop.internal.", "hop.internal", true},
		{"apex without the trailing dot", "hop.internal", "hop.internal", true},
		{"case is ignored", "Web.HOP.Internal.", "hop.internal", true},
		{"subdomain", "a.b.hop.internal.", "hop.internal", true},
		{"domain with a trailing dot", "web.hop.internal", "hop.internal.", true},
		{"domain with a leading dot", "web.hop.internal.", ".hop.internal", true},
		{"same ending letters, another label", "evilhop.internal.", "hop.internal", false},
		{"domain as an inner label", "hop.internal.example.com.", "hop.internal", false},
		{"parent of the domain", "internal.", "hop.internal", false},
		{"other name", "example.com.", "hop.internal", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := inMeshDomain(tc.query, tc.domain); got != tc.want {
				t.Errorf("inMeshDomain(%q, %q) = %v, want %v", tc.query, tc.domain, got, tc.want)
			}
		})
	}
}
