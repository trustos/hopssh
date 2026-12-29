package portmap

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// Another machine of the home has the outside port. The router says so (718),
// and any other port is free.
func TestUPnP_Map_PortTakenByAnother(t *testing.T) {
	var srv *httptest.Server
	mux := http.NewServeMux()
	var asked []string
	mux.HandleFunc("/ctl", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s := string(body)
		switch {
		case strings.Contains(s, "AddPortMapping"):
			port := strings.SplitN(strings.SplitN(s, "<NewExternalPort>", 2)[1], "<", 2)[0]
			asked = append(asked, port)
			if port == "4242" {
				w.WriteHeader(500)
				fmt.Fprint(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault><detail><UPnPError><errorCode>718</errorCode><errorDescription>ConflictInMappingEntry</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`)
				return
			}
			fmt.Fprint(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body></s:Body></s:Envelope>`)
		default:
			fmt.Fprint(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:GetExternalIPAddressResponse><NewExternalIPAddress>203.0.113.7</NewExternalIPAddress></u:GetExternalIPAddressResponse></s:Body></s:Envelope>`)
		}
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()
	c := NewUPnP()
	c.service = &upnpService{ControlURL: srv.URL + "/ctl", ServiceType: "urn:schemas-upnp-org:service:WANIPConnection:1"}
	got, _, err := mapFirst(context.Background(), c, 4242, []uint16{4242, 30001})
	if err != nil || got.Port() == 4242 {
		t.Fatalf("no other port was asked for: asked %v, got %v, %v", asked, got, err)
	}
}

// The machine has left the network of its mapping, and the new one offers none.
// Whoever was told the address must hear that it is gone.
func TestManager_LostMappingIsWithdrawn(t *testing.T) {
	home := true
	was := netip.MustParseAddrPort("203.0.113.7:4242")
	m := New(silentLogger(), 4242, "node")
	m.SetClients([]Client{&stubClient{name: "router", mapFn: func(uint16) (netip.AddrPort, time.Duration, error) {
		if home {
			home = false
			return was, time.Hour, nil
		}
		return netip.AddrPort{}, 0, fmt.Errorf("no router here")
	}}})
	m.probeTimeout = 50 * time.Millisecond
	type change struct{ old, cur netip.AddrPort }
	got := make(chan change, 4)
	m.OnChange(func(old, cur netip.AddrPort) { got <- change{old, cur} })
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	<-got
	m.ReProbe()
	select {
	case c := <-got:
		if c.old != was || c.cur.IsValid() {
			t.Fatalf("told %v -> %v", c.old, c.cur)
		}
	case <-time.After(time.Second):
		t.Fatalf("nobody was told that %s is gone (Current says %q)", was, m.Current())
	}
}
