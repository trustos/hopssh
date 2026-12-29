package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trustos/hopssh/internal/portmap"
)

// statusOutput is what `hop-agent status` prints for a device in the networks
// home and work, whose agent is agent; nil if none runs.
func statusOutput(t *testing.T, agent http.Handler) string {
	t.Helper()
	dir := t.TempDir()
	prevDir, prevActive := configDir, activeEnrollment
	t.Cleanup(func() { configDir, activeEnrollment = prevDir, prevActive })
	reg := &enrollmentRegistry{path: filepath.Join(dir, enrollmentsFile)}
	for _, name := range []string{"home", "work"} {
		if err := reg.Add(&Enrollment{Name: name, NodeID: "node-" + name, Endpoint: "https://cp.invalid"}); err != nil {
			t.Fatal(err)
		}
		writeNodeCert(t, filepath.Join(dir, name), time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
	}
	if agent != nil {
		srv := httptest.NewServer(localAuthMiddleware("test-bearer-token", agent))
		defer srv.Close()
		for file, text := range map[string]string{localAPITokenFile: "test-bearer-token", localAPIAddrFile: srv.Listener.Addr().String()} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(text+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	out := make(chan string)
	go func() { b, _ := io.ReadAll(r); out <- string(b) }()
	RunStatus([]string{"--config-dir", dir})
	w.Close()
	return <-out
}

func outsideLines(out string) (lines []string) {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Outside:") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestStatus_OutsidePort(t *testing.T) {
	const opened, none, asking = "203.0.113.7:31234 (port opened by the router)", "no port (%s)", "asking the router for a port"
	long := strings.Repeat("A", 5000)
	for _, tc := range []struct{ name, home, want string }{
		{"open", `,"outsidePort":{"address":"203.0.113.7:31234"}`, opened},
		{"refused", `,"outsidePort":{"reason":"the router refused every port asked for"}`, fmt.Sprintf(none, "the router refused every port asked for")},
		{"first probe", `,"outsidePort":{}`, asking},
		{"older agent", ``, ""},
		{"null", `,"outsidePort":null`, ""},
		{"newer agent, one more field", `,"outsidePort":{"address":"203.0.113.7:31234","protocol":"upnp"}`, opened},
		{"newer agent, another type", `,"outsidePort":"203.0.113.7:31234"`, ""},
		{"hostile reason", `,"outsidePort":{"reason":"\u001b[2J\nCert: forged\u202e"}`, fmt.Sprintf(none, "[2J Cert: forged")},
		{"long reason", `,"outsidePort":{"reason":"` + long + `"}`, fmt.Sprintf(none, long[:200]+"…")},
		{"hostile address", `,"outsidePort":{"address":"[fe80::1%\u001b[2J]:1"}`, asking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := statusOutput(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/local/status" {
					t.Errorf("asked %s %s", r.Method, r.URL)
				}
				fmt.Fprintf(w, `{"version":"x","enrollments":[{"name":"work"},{"name":"home"%s}]}`, tc.home)
			}))
			var want []string
			if tc.want != "" {
				want = []string{"      Outside:    " + tc.want}
			}
			if got := outsideLines(out); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("got %q, want %q", got, want)
			}
			if home, _, _ := strings.Cut(out, "• work"); len(want) == 1 && !strings.Contains(home, want[0]) {
				t.Errorf("not with the network it belongs to:\n%s", out)
			}
			if strings.ContainsAny(out, "\x1b\u202e") || strings.Count(out, "valid (expires in") != 2 {
				t.Errorf("output:\n%q", out)
			}
		})
	}
	for name, agent := range map[string]http.Handler{
		"no agent":        nil,
		"no such request": http.NotFoundHandler(),
		"not JSON":        http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "hello") }),
	} {
		if out := statusOutput(t, agent); len(outsideLines(out)) != 0 || strings.Count(out, "valid (expires in") != 2 {
			t.Errorf("%s:\n%s", name, out)
		}
	}
}

// From the Manager to the line: the running agent's local API and the CLI.
func TestStatus_OutsidePortOfARunningAgent(t *testing.T) {
	srv, h, _ := newTestLocalAPIServer(t, nil, nil)
	inst := newMeshInstance(addEnrollment(t, srv.client, "home"))
	addEnrollment(t, srv.client, "work") // not running
	srv.client.instances.add(inst)
	check := func(want string) {
		t.Helper()
		if got := strings.Join(outsideLines(statusOutput(t, h)), "\n"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	check("") // port mapping is off

	answer := make(chan error)
	pm := portmap.New(nil, 4242, "node-home")
	pm.SetClients([]portmap.Client{waitingRouter{answer}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inst.runPortmap(ctx, pm)
	defer inst.stopPortmap()
	check("      Outside:    asking the router for a port")

	answer <- errors.New("no answer")
	eventually(t, "a reason", func() bool { return inst.outsidePort().Reason != "" })
	check("      Outside:    no port (no router here opens ports)")

	pm.ReProbe()
	answer <- nil
	eventually(t, "an address", func() bool { return inst.outsidePort().Address != "" })
	check(fmt.Sprintf("      Outside:    203.0.113.7:%d (port opened by the router)", portmap.OutsidePorts("node-home")[0]))
}

// waitingRouter answers a request when the test says how.
type waitingRouter struct{ answer chan error }

func (waitingRouter) Name() string { return "waiting" }

func (r waitingRouter) Map(ctx context.Context, _, out uint16) (netip.AddrPort, time.Duration, error) {
	select {
	case err := <-r.answer:
		if err != nil {
			return netip.AddrPort{}, 0, err
		}
		return netip.AddrPortFrom(netip.MustParseAddr("203.0.113.7"), out), time.Hour, nil
	case <-ctx.Done():
		return netip.AddrPort{}, 0, ctx.Err()
	}
}

func (waitingRouter) Unmap(context.Context, uint16, uint16) error { return nil }
