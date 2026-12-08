package api

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/db"
	"github.com/trustos/hopssh/internal/mesh"
)

// Pointers to literals inside table-driven tests.
func ptrI64(v int64) *int64   { return &v }
func ptrStr(v string) *string { return &v }

// The dashboard's dot is the device's own report (decision of 2026-12-08,
// docs/wiki/decisions/desktop-status-and-device-list.md): green when it is
// online and reaches its lighthouse, amber ("degraded") when it is online but
// says it can't, grey when offline. A device with no report (an agent before
// v0.11.36, or a report older than nodeDegradedPeersStaleSeconds) is online.
// How many tunnels it has says nothing: a device alone with its lighthouse is
// fine, and one with tunnels but no lighthouse can set up no new one.
func TestNodeStatus_TheDevicesOwnReport(t *testing.T) {
	now := time.Now().Unix()
	fresh, old := ptrI64(now-10), ptrI64(now-nodeDegradedPeersStaleSeconds-1)
	since := ptrI64(now - 600)
	for _, c := range []struct {
		name      string
		n         db.Node
		want      string
		wantSince *int64
	}{
		{"reaches it", db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: fresh, LighthouseState: ptrStr("reached"), LighthouseSince: since}, "online", nil},
		{"can't reach it", db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: fresh, LighthouseState: ptrStr("unreachable"), LighthouseSince: since}, "degraded", since},
		{"can't reach it, no time", db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: fresh, LighthouseState: ptrStr("unreachable")}, "degraded", nil},
		{"still connecting", db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: fresh, LighthouseState: ptrStr("connecting"), LighthouseSince: since}, "online", nil},
		{"old agent, no report", db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: fresh, PeersDirect: ptrI64(0), PeersRelayed: ptrI64(0)}, "online", nil},
		{"alone, no tunnels", db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: fresh, PeersDirect: ptrI64(0), PeersRelayed: ptrI64(0), LighthouseState: ptrStr("reached")}, "online", nil},
		{"tunnels, no lighthouse", db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: fresh, PeersDirect: ptrI64(3), LighthouseState: ptrStr("unreachable"), LighthouseSince: since}, "degraded", since},
		{"report too old", db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: old, LighthouseState: ptrStr("unreachable")}, "online", nil},
		{"never reported peers", db.Node{Status: "online", LastSeenAt: fresh, LighthouseState: ptrStr("unreachable")}, "online", nil},
		{"offline", db.Node{Status: "online", LastSeenAt: ptrI64(now - 9999), PeersReportedAt: ptrI64(now - 9999), LighthouseState: ptrStr("unreachable")}, "offline", nil},
		{"pending", db.Node{Status: "pending"}, "pending", nil},
		{"lighthouse row", db.Node{Status: "online", NodeType: "lighthouse", LastSeenAt: fresh, PeersReportedAt: fresh, LighthouseState: ptrStr("unreachable")}, "online", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, gotSince := nodeStatus(&c.n, now)
			if got != c.want {
				t.Errorf("status %q, want %q", got, c.want)
			}
			if (gotSince == nil) != (c.wantSince == nil) || (gotSince != nil && *gotSince != *c.wantSince) {
				t.Errorf("lighthouseSince %v, want %v", gotSince, c.wantSince)
			}
		})
	}
}

// What the server keeps of a device's report: only the three states, and the
// time the device has been in its state (its own count of seconds, dated by
// the server's clock). A count is clamped to 30 days, and a negative one is 0.
func TestLighthouseReport_Kept(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	const thirtyDays = 30 * 24 * 60 * 60
	for _, c := range []struct {
		name  string
		r     *lighthouseReport
		state string // "" = nothing kept
		since int64  // when the state began; 0 = nothing kept
	}{
		{"none", nil, "", 0},
		{"reached", &lighthouseReport{State: "reached", For: 0}, "reached", 1_800_000_000},
		{"unreachable", &lighthouseReport{State: "unreachable", For: 500}, "unreachable", 1_799_999_500},
		{"connecting", &lighthouseReport{State: "connecting", For: 10}, "connecting", 1_799_999_990},
		{"unknown state", &lighthouseReport{State: "fine", For: 500}, "", 0},
		{"empty state", &lighthouseReport{For: 500}, "", 0},
		{"negative count", &lighthouseReport{State: "unreachable", For: -5}, "unreachable", 1_800_000_000},
		{"count over 30 days", &lighthouseReport{State: "unreachable", For: 1 << 40}, "unreachable", 1_800_000_000 - thirtyDays},
		{"30 days", &lighthouseReport{State: "unreachable", For: thirtyDays}, "unreachable", 1_800_000_000 - thirtyDays},
	} {
		t.Run(c.name, func(t *testing.T) {
			state, since := c.r.kept(now)
			gotState, gotSince := "", int64(0)
			if state != nil {
				gotState = *state
			}
			if since != nil {
				gotSince = *since
			}
			if gotState != c.state || gotSince != c.since {
				t.Errorf("kept %q %d, want %q %d", gotState, gotSince, c.state, c.since)
			}
		})
	}
}

// The time a device lost its lighthouse holds while it stays lost: a later
// report counts the same moment (its count grows with the minute), so the time
// does not move forward with every report. Before, it was the device's clock,
// clamped, and moved forward whenever that clock ran ahead.
func TestLighthouseReport_SinceHoldsAcrossReports(t *testing.T) {
	first := time.Unix(1_800_000_000, 0)
	_, a := (&lighthouseReport{State: "unreachable", For: 600}).kept(first)
	_, b := (&lighthouseReport{State: "unreachable", For: 660}).kept(first.Add(time.Minute))
	if a == nil || b == nil {
		t.Fatalf("a report was kept as no time: first %v, later %v", a, b)
	}
	if *a != *b {
		t.Errorf("the outage was dated %d, then %d; want the same moment", *a, *b)
	}
}

// The network's header says what its lighthouse is doing, from the
// lighthouse process here and what the devices say about it: failed to start
// (with why), starting, idle until a device checks in, running with no device
// online, running while every online device says it can't reach it, running.
// A device that does not say (an old agent) or is still connecting is no
// verdict, so the header stays "running".
func TestLighthouseHeader(t *testing.T) {
	now := time.Now().Unix()
	fresh := ptrI64(now - 10)
	dev := func(state string) *db.Node {
		n := &db.Node{Status: "online", LastSeenAt: fresh, PeersReportedAt: fresh}
		if state != "" {
			n.LighthouseState = ptrStr(state)
		}
		return n
	}
	offline := &db.Node{Status: "online", LastSeenAt: ptrI64(now - 9999), LighthouseState: ptrStr("unreachable")}
	pending := &db.Node{Status: "pending"}
	for _, c := range []struct {
		name, state, why string
		nodes            []*db.Node
		want             NetworkLighthouse
	}{
		{"failed", mesh.LighthouseFailed, "bind: in use", []*db.Node{dev("reached")}, NetworkLighthouse{State: "failed", Error: "bind: in use"}},
		{"starting", mesh.LighthouseStarting, "", nil, NetworkLighthouse{State: "starting"}},
		{"idle", mesh.LighthouseIdle, "", []*db.Node{offline}, NetworkLighthouse{State: "idle"}},
		{"no devices", mesh.LighthouseRunning, "", nil, NetworkLighthouse{State: "no-devices"}},
		{"none online", mesh.LighthouseRunning, "", []*db.Node{offline, pending}, NetworkLighthouse{State: "no-devices"}},
		{"none reaches it", mesh.LighthouseRunning, "", []*db.Node{dev("unreachable"), dev("unreachable"), offline}, NetworkLighthouse{State: "no-link"}},
		{"one reaches it", mesh.LighthouseRunning, "", []*db.Node{dev("unreachable"), dev("reached")}, NetworkLighthouse{State: "running"}},
		{"one is connecting", mesh.LighthouseRunning, "", []*db.Node{dev("unreachable"), dev("connecting")}, NetworkLighthouse{State: "running"}},
		{"an old agent", mesh.LighthouseRunning, "", []*db.Node{dev("unreachable"), dev("")}, NetworkLighthouse{State: "running"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := lighthouseHeader(c.state, c.why, c.nodes, now); got != c.want {
				t.Errorf("%+v, want %+v", got, c.want)
			}
		})
	}
}

// The certificate renewal's beat carries no report, so it must go through
// RecordLiveness: a RecordHeartbeat with empty values would erase the report
// of a heartbeat waiting for the flush (see TestRecordHeartbeat_
// BeatWithoutReportKeepsThePendingOne in internal/db). The flush is 5 s, so an
// end-to-end test cannot make this race happen on demand; the call is pinned
// here instead.
func TestRenew_BeatWithoutReportIsLiveness(t *testing.T) {
	src, err := os.ReadFile("renew.go")
	if err != nil {
		t.Fatalf("read renew.go: %v", err)
	}
	if !strings.Contains(string(src), "h.Nodes.RecordLiveness(node.ID, captureAgentIP(r))") {
		t.Error("the certificate renewal must record its beat with RecordLiveness: a RecordHeartbeat with no report erases the heartbeat waiting for the flush")
	}
}
