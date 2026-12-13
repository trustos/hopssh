package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/db"
)

// Exit nodes (docs/wiki/decisions/exit-nodes.md): what the server makes of
// what devices report, and the state it answers with.

func TestParseExitReport(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want *exitReport
	}{
		{"", nil},
		{"not json", nil},
		{`{"serving":true,"reason":"userspace"}`, &exitReport{Serving: true}}, // serving: no reason
		{`{"serving":false,"reason":"no-nat-tool"}`, &exitReport{Reason: "no-nat-tool"}},
		{`{"serving":false,"reason":"<script>"}`, &exitReport{Reason: "other"}},
		{`{"use":{"via":"n1","setAt":5,"state":"ready"}}`, &exitReport{Use: &exitUseReport{Via: "n1", SetAt: 5, State: "ready"}}},
		{`{"use":{"via":"n1","setAt":5,"state":"weird"}}`, &exitReport{Use: &exitUseReport{Via: "n1", SetAt: 5}}},
	} {
		got := parseExitReport(json.RawMessage(tc.raw))
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(tc.want)
		if string(g) != string(w) {
			t.Errorf("%s: got %s, want %s", tc.raw, g, w)
		}
	}
}

// exitNetwork is a network of nodes: exit, offered and forwarding; quiet,
// offered but not seen for an hour; plain, not offered; laptop, which
// uses exit.
func exitNetwork() (map[string]*db.Node, map[string]*db.Exit) {
	now := time.Now().Unix()
	hourAgo := now - 3600
	serving := `{"serving":true}`
	nodes := map[string]*db.Node{
		"exit":   {ID: "exit", Status: "online", LastSeenAt: &now, Hostname: "exit-box", NebulaIP: "10.42.1.2/24"},
		"quiet":  {ID: "quiet", Status: "online", LastSeenAt: &hourAgo},
		"plain":  {ID: "plain", Status: "online", LastSeenAt: &now},
		"laptop": {ID: "laptop", Status: "online", LastSeenAt: &now},
	}
	exits := map[string]*db.Exit{
		"exit":   {NodeID: "exit", Offer: true, Report: serving, CertUnsafe: "0.0.0.0/0"},
		"quiet":  {NodeID: "quiet", Offer: true, Report: serving, CertUnsafe: "0.0.0.0/0"},
		"plain":  {NodeID: "plain"},
		"laptop": {NodeID: "laptop", Via: "exit", SetAt: 1},
	}
	return nodes, exits
}

func TestExitState(t *testing.T) {
	nodes, exits := exitNetwork()
	check := func(what, via, want string) {
		t.Helper()
		if got := exitState(via, nodes, exits); got != want {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}
	check("no exit", "", exitNone)
	check("forwarding exit", "exit", exitReady)
	check("exit not seen for an hour", "quiet", exitOffline)
	check("node not offered", "plain", exitGone)
	check("deleted node", "deleted", exitGone)

	exits["exit"].CertUnsafe = ""
	check("cert without 0.0.0.0/0 (not renewed yet)", "exit", exitOffline)
	exits["exit"].CertUnsafe = "0.0.0.0/0"

	exits["exit"].Report = `{"serving":false,"reason":"userspace"}`
	check("exit says it does not forward", "exit", exitOffline)
	exits["exit"].Report = ""
	check("exit never reported", "exit", exitOffline)
	exits["exit"].Report = `{"serving":true}`

	exits["exit"].Offer = false
	check("offer withdrawn", "exit", exitGone)
}

func TestValidExitChoice(t *testing.T) {
	nodes, exits := exitNetwork()
	for _, tc := range []struct {
		node, via string
		ok        bool
	}{
		{"laptop", "exit", true},
		{"laptop", "quiet", true}, // offline exits may be chosen: traffic is blocked until it is back
		{"laptop", "laptop", false},
		{"laptop", "plain", false},
		{"laptop", "deleted", false},
		{"quiet", "exit", false}, // an exit uses none: no chains
	} {
		why := validExitChoice(nodes[tc.node], tc.via, nodes, exits)
		if (why == "") != tc.ok {
			t.Errorf("%s via %s: %q, want ok=%v", tc.node, tc.via, why, tc.ok)
		}
	}
}

func TestNodeExit(t *testing.T) {
	nodes, exits := exitNetwork()
	if got := nodeExit(nodes["plain"], nodes, exits); got != nil {
		t.Errorf("a node that neither offers nor uses an exit: %+v, want nil", got)
	}
	if got := nodeExit(nodes["exit"], nodes, exits); got == nil || !got.Offer || !got.Ready || got.Reason != "" {
		t.Errorf("forwarding exit: %+v", got)
	}
	exits["quiet"].Report = `{"serving":false,"reason":"incoming-blocked"}`
	if got := nodeExit(nodes["quiet"], nodes, exits); got == nil || got.Ready || got.Reason != "incoming-blocked" {
		t.Errorf("exit that does not forward: %+v, want its reason", got)
	}
	if got := nodeExit(nodes["laptop"], nodes, exits); got == nil || got.Offer || got.Via != "exit" || got.State != exitReady {
		t.Errorf("user of an exit: %+v", got)
	}
}
