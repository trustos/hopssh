//go:build !windows

package api_test

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trustos/hopssh/internal/e2etest"
	"github.com/trustos/hopssh/internal/fwpolicy"
)

type fwDevice struct {
	NodeID      string
	Expected    string
	Fingerprint string
	Error       string
	ReloadError string
	Blocked     bool
	ReportedAt  int64
}

// TestE2E_FirewallDelivery: phase 2 of docs/wiki/concepts/firewall-rules.md.
// The heartbeat answer of a managed network carries the policy for the
// device that asked; the device's next heartbeat reports what it runs, and
// the network's firewall answer shows each device's report.
func TestE2E_FirewallDelivery(t *testing.T) {
	h := newHousehold(t)
	box, nas, tv := h.owner.Enroll(h.net.ID, "box"), h.owner.Enroll(h.net.ID, "nas"), h.owner.Enroll(h.net.ID, "tv")
	as := func(e e2etest.Enrollment) *e2etest.Client { c := h.s.Anonymous(); c.Token = e.AgentToken; return c }
	beat := func(e e2etest.Enrollment, report *fwpolicy.Ack) *fwpolicy.Delivered {
		t.Helper()
		body := M{"nodeId": e.NodeID}
		if report != nil {
			body["firewall"] = report
		}
		var out struct{ Firewall *fwpolicy.Delivered }
		as(e).Want(200, "POST", "/api/heartbeat", body, &out)
		return out.Firewall
	}
	ip := func(e e2etest.Enrollment) string { return strings.TrimSuffix(e.NebulaIP, "/24") }
	check := func(who string, d *fwpolicy.Delivered, preset string, want ...fwpolicy.DeliveredRule) {
		t.Helper()
		if d == nil {
			t.Errorf("%s: no policy in the heartbeat answer", who)
			return
		}
		if want == nil {
			want = []fwpolicy.DeliveredRule{}
		}
		if d.Preset != preset || !reflect.DeepEqual(d.Rules, want) {
			t.Errorf("%s got preset %q, rules %+v; want %q, %+v", who, d.Preset, d.Rules, preset, want)
		}
		if d.Fingerprint != d.Sum() {
			t.Errorf("%s: fingerprint %q is not that of the policy", who, d.Fingerprint)
		}
	}
	fw := h.url("/firewall")
	devices := func(c *e2etest.Client, path string) map[string]fwDevice {
		t.Helper()
		var p struct{ Devices []fwDevice }
		c.Want(200, "GET", path, nil, &p)
		out := map[string]fwDevice{}
		for _, d := range p.Devices {
			out[d.NodeID] = d
		}
		return out
	}
	icmp := fwpolicy.DeliveredRule{Proto: "icmp", Port: "any"}

	// Nobody chose rules yet: the devices keep the block they were enrolled
	// with, so the answer carries none, and the firewall answer expects none.
	if d := beat(nas, nil); d != nil {
		t.Fatalf("a network nobody managed sends a policy: %+v", d)
	}
	if d := devices(h.member, fw); len(d) != 3 || d[nas.NodeID].Expected != "" {
		t.Errorf("devices of a network nobody managed: %+v", d)
	}

	// A save: each device gets the rules that reach it.
	h.admin.With("If-Match", version(0)).Want(200, "PUT", fw, M{"preset": "ping", "rules": []M{
		{"proto": "tcp", "port": "8096", "sourceNodeId": tv.NodeID, "targetNodeId": nas.NodeID},
		{"proto": "tcp", "port": "22", "targetNodeId": box.NodeID},
		{"proto": "icmp", "port": "any"},
	}}, nil)
	jellyfin := fwpolicy.DeliveredRule{Proto: "tcp", Port: "8096", Source: ip(tv)}
	check("nas", beat(nas, nil), "ping", icmp, jellyfin)
	check("box", beat(box, nil), "ping", icmp, fwpolicy.DeliveredRule{Proto: "tcp", Port: "22"})
	check("tv", beat(tv, nil), "ping", icmp)

	// An attached set adds its rules. Detached, they go, and the network
	// stays managed.
	var set fwSet
	h.owner.Want(201, "POST", "/api/firewall/sets", M{"name": "discovery", "rules": []M{{"proto": "udp", "port": "7359", "sourceNodeId": tv.NodeID}}}, &set)
	setOn := "/api/networks/" + h.net.ID + "/firewall/sets/" + set.ID
	h.owner.Want(204, "PUT", setOn, nil, nil)
	withSet := beat(nas, nil)
	check("nas with the set", withSet, "ping", icmp, jellyfin, fwpolicy.DeliveredRule{Proto: "udp", Port: "7359", Source: ip(tv)})
	if withSet != nil && devices(h.member, fw)[nas.NodeID].Expected != withSet.Fingerprint {
		t.Errorf("the firewall answer expects another policy than the heartbeat sends, with a set attached")
	}
	h.owner.Want(204, "DELETE", setOn, nil, nil)
	d := beat(nas, nil)
	check("nas without the set", d, "ping", icmp, jellyfin)
	if d == nil {
		t.FailNow()
	}

	// Reports: none yet, then what the device says, kept from the first time
	// it said it.
	if dev := devices(h.member, fw)[nas.NodeID]; dev.Expected != d.Fingerprint || dev.ReportedAt != 0 || dev.Fingerprint != "" {
		t.Errorf("before a report: %+v, want expected %s and nothing reported", dev, d.Fingerprint)
	}
	beat(nas, &fwpolicy.Ack{Fingerprint: d.Fingerprint})
	first := devices(h.member, fw)[nas.NodeID]
	if first.Fingerprint != d.Fingerprint || first.Error != "" || first.ReportedAt == 0 {
		t.Errorf("after the report: %+v", first)
	}
	time.Sleep(1100 * time.Millisecond) // a report time is in seconds
	beat(nas, &fwpolicy.Ack{Fingerprint: d.Fingerprint})
	if again := devices(h.member, fw)[nas.NodeID]; again != first {
		t.Errorf("the same report again changed it: %+v, was %+v", again, first)
	}
	beat(box, &fwpolicy.Ack{Error: "rule 2: proto must be tcp"})
	if dev := devices(h.member, fw)[box.NodeID]; dev.Fingerprint != "" || dev.Error != "rule 2: proto must be tcp" || dev.ReportedAt < first.ReportedAt {
		t.Errorf("a refusal: %+v", dev)
	}

	// A report that is not one is ignored, and the heartbeat still answers:
	// a bug in it must not take the device offline.
	for _, bad := range []fwpolicy.Ack{{Fingerprint: "zz"}, {Fingerprint: strings.Repeat("a", 65)}, {Fingerprint: strings.ToUpper(d.Fingerprint)}} {
		check("tv after a bad report", beat(tv, &bad), "ping", icmp)
		if dev := devices(h.member, fw)[tv.NodeID]; dev.ReportedAt != 0 {
			t.Errorf("report %+v was stored: %+v", bad, dev)
		}
	}
	// A long reason is cut, and control characters become spaces.
	beat(tv, &fwpolicy.Ack{Error: "a\nb\x00" + strings.Repeat("я", 400)})
	if dev := devices(h.member, fw)[tv.NodeID]; !strings.HasPrefix(dev.Error, "a b ") || utf8.RuneCountInString(dev.Error) != 300 {
		t.Errorf("a long reason with control characters: %d characters, %.8q…", utf8.RuneCountInString(dev.Error), dev.Error)
	}

	// A rule whose source node was deleted matches nothing, and is left out.
	h.owner.Want(204, "DELETE", h.url("/nodes/%s", tv.NodeID), nil, nil)
	check("nas after the TV's delete", beat(nas, nil), "ping", icmp)
	if d := devices(h.member, fw); len(d) != 2 {
		t.Errorf("devices after a delete: %+v", d)
	}

	// Another network that nobody managed: nothing.
	lab := h.owner.CreateNetwork("lab")
	if d := beat(h.owner.Enroll(lab.ID, "labbox"), nil); d != nil {
		t.Errorf("another network nobody managed sends a policy: %+v", d)
	}
}

// TestE2E_FirewallTCPNetworkToAll: a network from before migration 009 keeps
// TCP only until its owner or an admin chooses "Everything" in its Firewall
// tab (item 4 of the plan). Until then its devices get nothing and keep the
// block they joined with. After the save each gets the preset with no rules;
// "TCP only" again goes out as such, since the network stays managed.
func TestE2E_FirewallTCPNetworkToAll(t *testing.T) {
	h := newHousehold(t)
	h.s.Exec("UPDATE networks SET firewall_preset = 'tcp' WHERE id = ?", h.net.ID)
	box := h.owner.Enroll(h.net.ID, "box")
	agent := h.s.Anonymous()
	agent.Token = box.AgentToken
	beat := func() *fwpolicy.Delivered {
		t.Helper()
		var out struct{ Firewall *fwpolicy.Delivered }
		agent.Want(200, "POST", "/api/heartbeat", M{"nodeId": box.NodeID}, &out)
		return out.Firewall
	}
	fw := h.url("/firewall")
	var p fwPolicy
	h.admin.Want(200, "GET", fw, nil, &p)
	if p.Preset != "tcp" || p.Managed || !p.CanEdit {
		t.Fatalf("a network from before migration 009, to an admin: preset %q, managed %v, can edit %v; want tcp, false, true", p.Preset, p.Managed, p.CanEdit)
	}
	if d := beat(); d != nil {
		t.Fatalf("a network nobody moved sends a policy: %+v", d)
	}
	for i, preset := range []string{"all", "tcp"} {
		h.admin.With("If-Match", version(int64(i))).Want(200, "PUT", fw, M{"preset": preset, "rules": []M{}}, nil)
		if d := beat(); d == nil || d.Preset != preset || len(d.Rules) != 0 || d.Fingerprint != d.Sum() {
			t.Errorf("after a save of %q the heartbeat answer carries %+v", preset, d)
		}
	}
}

// TestE2E_FirewallDeliveryUsesThePreset: the policy a managed network's
// heartbeat answer carries names that network's preset, whichever it is. The
// heartbeat once named "ping" whatever the network had saved (4428eea).
// TestE2E_FirewallDelivery saves only "ping", which a fixed "ping" also
// passes, so it cannot tell the two apart.
func TestE2E_FirewallDeliveryUsesThePreset(t *testing.T) {
	h := newHousehold(t)
	box := h.owner.Enroll(h.net.ID, "box")
	agent := h.s.Anonymous()
	agent.Token = box.AgentToken
	fw := h.url("/firewall")
	for i, preset := range []string{"all", "tcp"} {
		h.admin.With("If-Match", version(int64(i))).Want(200, "PUT", fw, M{"preset": preset, "rules": []M{{"proto": "icmp", "port": "any"}}}, nil)
		var out struct{ Firewall *fwpolicy.Delivered }
		agent.Want(200, "POST", "/api/heartbeat", M{"nodeId": box.NodeID}, &out)
		if out.Firewall == nil {
			t.Fatalf("a managed network with preset %q: no policy in the heartbeat answer", preset)
		}
		if out.Firewall.Preset != preset {
			t.Errorf("a managed network with preset %q: the heartbeat answer names %q, not the network's preset", preset, out.Firewall.Preset)
		}
	}
}

// TestE2E_FirewallReloadFault: a device whose last reload of its config failed
// says so in its report, whatever its policy fingerprint; the policy's own
// refusal is kept apart from it. A heartbeat without a report says the device
// has no reload fault (the agent sends one only while it has one), and a
// reason is kept to maxReportError characters with control characters made
// spaces, as the policy's refusal is.
func TestE2E_FirewallReloadFault(t *testing.T) {
	h := newHousehold(t)
	box := h.owner.Enroll(h.net.ID, "box")
	agent := h.s.Anonymous()
	agent.Token = box.AgentToken
	fw := h.url("/firewall")
	h.admin.With("If-Match", version(0)).Want(200, "PUT", fw, M{"preset": "ping", "rules": []M{}}, nil)
	device := func() fwDevice {
		t.Helper()
		// A fresh value each time: decoding into a reused slice keeps the
		// fields that an empty (omitted) field left out, such as an old error.
		var p struct{ Devices []fwDevice }
		h.owner.Want(200, "GET", fw, nil, &p)
		for _, d := range p.Devices {
			if d.NodeID == box.NodeID {
				return d
			}
		}
		t.Fatalf("the network's firewall answer names no device %s", box.NodeID)
		return fwDevice{}
	}
	expected := device().Expected
	if expected == "" {
		t.Fatal("a managed network's device expects no policy")
	}
	beat := func(report *fwpolicy.Ack) {
		t.Helper()
		body := M{"nodeId": box.NodeID}
		if report != nil {
			body["firewall"] = report
		}
		agent.Want(200, "POST", "/api/heartbeat", body, nil)
	}

	// The device runs the policy; its last reload failed. The dashboard shows
	// the fault, not "Applied".
	beat(&fwpolicy.Ack{Fingerprint: expected, ReloadError: "the reload of the config failed: bad yaml"})
	if d := device(); d.ReloadError != "the reload of the config failed: bad yaml" || d.Fingerprint != expected || d.Error != "" {
		t.Errorf("a failed reload with the policy in place: %+v", d)
	}

	// A policy refusal and a reload fault are two fields.
	beat(&fwpolicy.Ack{Fingerprint: expected, Error: "Nebula refuses it: bad", ReloadError: "the reload of the config did not finish"})
	if d := device(); d.Error != "Nebula refuses it: bad" || d.ReloadError != "the reload of the config did not finish" {
		t.Errorf("a refusal and a reload fault: %+v", d)
	}

	// The reason is cut and cleaned as a refusal's is.
	long := "ab\x07cd\te" + strings.Repeat("r", 400)
	beat(&fwpolicy.Ack{Fingerprint: expected, ReloadError: long})
	want := "ab cd e" + strings.Repeat("r", 300-7)
	if d := device(); d.ReloadError != want {
		t.Errorf("a long reload error stored as %d characters %q, want the first 300 with control characters as spaces", utf8.RuneCountInString(d.ReloadError), d.ReloadError[:min(len(d.ReloadError), 12)])
	}

	// The fault clears when the device reports none: its next report has no
	// reload error (the device sends one only while it has a fault).
	beat(&fwpolicy.Ack{Fingerprint: expected})
	if d := device(); d.ReloadError != "" {
		t.Errorf("after a report without a fault: %+v", d)
	}

	// A device that sends no report at all clears a fault it stored.
	beat(&fwpolicy.Ack{Fingerprint: expected, ReloadError: "the reload of the config failed: again"})
	beat(nil)
	if d := device(); d.ReloadError != "" {
		t.Errorf("after a heartbeat without a report: %+v", d)
	}
}
