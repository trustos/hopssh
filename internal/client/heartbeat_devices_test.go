package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/slackhq/nebula"
)

// A device whose only tunnel is to its lighthouse has no peers. The heartbeat
// must still say so: "peers": [] tells the server the old list is gone. An
// omitted list keeps the old one (peer_state is COALESCEd on the server), while
// the counts say 0, so the dashboard keeps showing peers that are no longer there.
func TestAddPeerFields_LighthouseOnlyHostmapSendsEmptyPeers(t *testing.T) {
	lh := netip.MustParseAddr("10.42.1.1")
	hosts := []nebula.ControlHostInfo{{
		VpnAddrs:      []netip.Addr{lh},
		CurrentRemote: netip.MustParseAddrPort("198.51.100.1:42001"),
	}}
	direct, relayed, peers := classifyDevices(hosts, nil, 0, map[netip.Addr]struct{}{lh: {}})

	body := map[string]any{}
	addPeerFields(body, direct, relayed, peers, nil, time.Unix(1_800_000_000, 0))
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if string(got["peers"]) != "[]" {
		t.Errorf(`"peers" = %s, want []; body %s`, got["peers"], raw)
	}
	if string(got["peersDirect"]) != "0" || string(got["peersRelayed"]) != "0" {
		t.Errorf("counts %s/%s, want 0/0; body %s", got["peersDirect"], got["peersRelayed"], raw)
	}
}

// The lighthouse state goes to the server as how long it has lasted, in whole
// seconds on this device's clock ("for"), not as a time: the server counts from
// its own clock. A state that began after now (a clock stepped back) is 0.
func TestAddPeerFields_LighthouseSendsHowLongTheStateLasted(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name  string
		since time.Time
		want  float64
	}{
		{"95 s and a bit", now.Add(-95*time.Second - 400*time.Millisecond), 95},
		{"began after now", now.Add(5 * time.Second), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reach := &reachSnapshot{At: now, Lighthouse: reachReached, Since: tc.since}
			body := map[string]any{}
			addPeerFields(body, 0, 0, []PeerDetail{}, reach, now)
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Lighthouse map[string]any `json:"lighthouse"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Lighthouse["state"] != reachReached || got.Lighthouse["for"] != tc.want {
				t.Errorf("lighthouse %v, want state %q for %v; body %s", got.Lighthouse, reachReached, tc.want, raw)
			}
			if _, has := got.Lighthouse["since"]; has {
				t.Errorf("lighthouse still carries since: %v", got.Lighthouse)
			}
		})
	}
}

// The server names each device's physical address (the one it last checked in
// from) in the heartbeat answer, and the device list carries it. Without one,
// the field is left out of the JSON.
func TestSendHeartbeat_PeerInfoCarriesPhysicalIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"peerInfo":{` +
			`"10.42.1.5":{"name":"nas","status":"online","physicalIp":"203.0.113.7"},` +
			`"10.42.1.6":{"name":"laptop","status":"online"}}}`))
	}))
	defer srv.Close()
	inst := newHTTPTestInstance(t, srv.URL)
	if err := sendHeartbeat(inst); err != nil {
		t.Fatal(err)
	}
	devices := buildDevices(nil, inst, nil, nil)
	if len(devices) != 2 {
		t.Fatalf("devices %+v; want nas and laptop", devices)
	}
	if devices[0].Name != "nas" || devices[0].PhysicalIP != "203.0.113.7" {
		t.Errorf("nas: %+v; want physicalIp 203.0.113.7", devices[0])
	}
	// The wire name is part of the contract: /local/peers carries it as physicalIp.
	raw, err := json.Marshal(devices[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"physicalIp":"203.0.113.7"`) {
		t.Errorf("nas's JSON %s has no physicalIp", raw)
	}
	raw, err = json.Marshal(devices[1])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "physicalIp") {
		t.Errorf("laptop has no physicalIp from the server, but its JSON is %s", raw)
	}
}

// The server's clock is two minutes ahead of this device's, and its timestamps
// (lastSeenAt, createdAt) reach /local/peers on this device's clock. The offset
// is measured from the Date header of each accepted heartbeat answer, which has
// whole seconds, so the device-side times are good to about a second. A
// heartbeat without a usable Date keeps the offset of the last one that had it.
func TestSendHeartbeat_DeviceListOnThisDevicesClock(t *testing.T) {
	const (
		dateOK = iota
		dateMissing
		dateGarbage
	)
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverNow := time.Now().Add(120 * time.Second)
		switch mode.Load() {
		case dateOK:
			w.Header().Set("Date", serverNow.UTC().Format(http.TimeFormat))
		case dateMissing:
			w.Header()["Date"] = nil
		case dateGarbage:
			w.Header().Set("Date", "yesterday, probably")
		}
		// nas as the server stamps it: seen a minute ago, joined an hour ago.
		// laptop has no times: zero is "never", and it stays zero.
		fmt.Fprintf(w, `{"peerInfo":{"10.42.1.5":{"name":"nas","status":"online","lastSeenAt":%d,"createdAt":%d},`+
			`"10.42.1.6":{"name":"laptop","status":"online"}}}`,
			serverNow.Unix()-60, serverNow.Unix()-3600)
	}))
	defer srv.Close()
	inst := newHTTPTestInstance(t, srv.URL)

	beat := func(step string, m int32) {
		t.Helper()
		mode.Store(m)
		if err := sendHeartbeat(inst); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		devices := buildDevices(nil, inst, nil, nil)
		if len(devices) != 2 {
			t.Fatalf("%s: devices %+v; want nas and laptop", step, devices)
		}
		// ±2 s: the Date header is whole seconds, and this clock is read a
		// moment after the answer, perhaps across a second boundary.
		now := time.Now().Unix()
		if d := devices[0].LastSeenAt - (now - 60); d < -2 || d > 2 {
			t.Errorf("%s: lastSeenAt %d, this device's clock says %d (a minute ago)", step, devices[0].LastSeenAt, now-60)
		}
		if d := devices[0].CreatedAt - (now - 3600); d < -2 || d > 2 {
			t.Errorf("%s: createdAt %d, this device's clock says %d (an hour ago)", step, devices[0].CreatedAt, now-3600)
		}
		if devices[1].LastSeenAt != 0 || devices[1].CreatedAt != 0 {
			t.Errorf("%s: laptop's times %d/%d; no times must stay 0", step, devices[1].LastSeenAt, devices[1].CreatedAt)
		}
	}
	beat("with a Date header", dateOK)
	beat("with no Date header", dateMissing)
	beat("with an unreadable Date header", dateGarbage)
}

// Without Nebula's control (the mesh is down) the heartbeat says nothing about
// peers: the counts would read 0 and overwrite the server's last good report.
func TestSendHeartbeat_NoPeerFieldsWithoutNebula(t *testing.T) {
	var body map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}))
	defer srv.Close()
	if err := sendHeartbeat(newHTTPTestInstance(t, srv.URL)); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"peers", "peersDirect", "peersRelayed", "lighthouse"} {
		if _, has := body[k]; has {
			t.Errorf("%s sent with no control: %s", k, body[k])
		}
	}
}

// A 204 answer is an accepted heartbeat too, so its Date sets the offset. The
// first answer (200) says the server is two minutes ahead and names nas; the
// second (204, no body) says half a minute. nas's stamp is the same, so on the
// newer offset it reads half a minute ahead of this device, not two minutes.
func TestSendHeartbeat_NoContentAnswerSetsTheClock(t *testing.T) {
	var beats atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if beats.Add(1) == 1 {
			serverNow := time.Now().Add(120 * time.Second)
			w.Header().Set("Date", serverNow.UTC().Format(http.TimeFormat))
			fmt.Fprintf(w, `{"peerInfo":{"10.42.1.5":{"name":"nas","status":"online","lastSeenAt":%d}}}`, serverNow.Unix()-60)
			return
		}
		w.Header().Set("Date", time.Now().Add(30*time.Second).UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	inst := newHTTPTestInstance(t, srv.URL)
	for range 2 {
		if err := sendHeartbeat(inst); err != nil {
			t.Fatal(err)
		}
	}
	devices := buildDevices(nil, inst, nil, nil)
	if len(devices) != 1 {
		t.Fatalf("devices %+v; want nas", devices)
	}
	if now := time.Now().Unix(); devices[0].LastSeenAt < now+28 || devices[0].LastSeenAt > now+32 {
		t.Errorf("lastSeenAt %d, want about %d (the 204's offset, half a minute)", devices[0].LastSeenAt, now+30)
	}
}
