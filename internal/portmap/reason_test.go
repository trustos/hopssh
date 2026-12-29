package portmap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sirupsen/logrus"
)

// logLines keeps what the Manager logs at info level and above.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) Levels() []logrus.Level { return logrus.AllLevels }

func (l *logLines) Fire(e *logrus.Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf("%s: %s %v", e.Level, e.Message, e.Data[logrus.ErrorKey]))
	return nil
}

func (l *logLines) with(text string) (out []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, text) {
			out = append(out, line)
		}
	}
	return out
}

func recorded(level logrus.Level) (*logrus.Logger, *logLines) {
	l, lines := logrus.New(), &logLines{}
	l.SetOutput(io.Discard)
	l.SetLevel(level)
	l.AddHook(lines)
	return l, lines
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

// failing is a protocol that ends with err.
func failing(err error) Client {
	return &stubClient{name: "failing", mapFn: func(uint16) (netip.AddrPort, time.Duration, error) {
		return netip.AddrPort{}, 0, err
	}}
}

// What a router says to the real clients, and the reason that comes of it.
func TestReason_OfEachAnswer(t *testing.T) {
	ports := []uint16{30001, 30002, 30003, 30004}
	reason := func(c Client) string {
		ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
		defer cancel()
		_, _, err := mapFirst(ctx, c, 4242, ports)
		if err == nil {
			t.Fatal("a port was granted")
		}
		return whyOf(err).String()
	}

	upnp := func(add func(out, in, lease int) int) Client { c, _ := igd(t, add); return c }
	always := func(code int) Client { return upnp(func(int, int, int) int { return code }) }
	onlySame := func(code int) Client {
		return upnp(func(out, in, _ int) int {
			if out != in {
				return 724
			}
			return code
		})
	}
	private := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<Envelope><Body><GetExternalIPAddressResponse><NewExternalIPAddress>192.168.1.7</NewExternalIPAddress></GetExternalIPAddressResponse></Body></Envelope>`)
	}))
	defer private.Close()
	behind := NewUPnP()
	behind.service = &upnpService{ControlURL: private.URL}
	for _, tc := range []struct {
		name string
		c    Client
		want why
	}{
		{"718", always(718), whyAllRefused},
		{"729", always(729), whyAllRefused},
		{"606", always(606), whyNotAllowed},
		{"501", always(501), whyAnswered},
		{"724, then 718", onlySame(718), whySamePort},
		{"724, then 606", onlySame(606), whyNotAllowed},
		{"718, then silence", upnp(func(out, _, _ int) int {
			if out != 30001 {
				time.Sleep(time.Second)
			}
			return 718
		}), whyAnswered},
		{"private address", behind, whyNoPublicAddr},
		{"no gateway", noGateway{errors.New("no default route")}, whyNoGateway},
		{"no UPnP", failing(errNoIGD), whySilent},
	} {
		if got := reason(tc.c); got != tc.want.String() {
			t.Errorf("UPnP, %s: %q, want %q", tc.name, got, tc.want)
		}
	}

	// NAT-PMP and PCP. code answers the request for a port; ip is the outside
	// address; mute says nothing at all.
	gw := netip.MustParseAddr("127.0.0.1")
	for _, tc := range []struct {
		name       string
		ip         [4]byte
		pmp, pcp   byte
		mute       bool
		wPMP, wPCP why
	}{
		{"taken", [4]byte{203, 0, 113, 7}, natpmpRCOutOfResources, pcpRCCannotProvideExternal, false, whyAllRefused, whyAllRefused},
		{"not authorized", [4]byte{203, 0, 113, 7}, natpmpRCNotAuthorized, pcpRCNotAuthorized, false, whyNotAllowed, whyNotAllowed},
		{"another code", [4]byte{203, 0, 113, 7}, natpmpRCNetworkFailure, 9, false, whyAnswered, whyAnswered},
		{"no address", [4]byte{}, 0, 0, false, whyNoPublicAddr, whyNoPublicAddr},
		{"silence", [4]byte{}, 0, 0, true, whySilent, whySilent},
	} {
		server := newMockNATPMPServer(t, func(req []byte) ([]byte, bool) {
			switch {
			case tc.mute:
				return nil, false
			case req[0] == pcpVersion:
				resp := buildPCPMapResponseFor(req, 31000, tc.ip, 7200)
				resp[3] = tc.pcp
				return resp, true
			case req[1] == natpmpOpExternalAddr:
				return extAddrResponse(natpmpRCSuccess, tc.ip), true
			}
			return mapResponse(uint16(tc.pmp), 4242, 31000, 7200), true
		})
		testOverrideDialPort = server.Port()
		if got := reason(NewNATPMP(gw)); got != tc.wPMP.String() {
			t.Errorf("NAT-PMP, %s: %q, want %q", tc.name, got, tc.wPMP)
		}
		if got := reason(NewPCP(gw)); got != tc.wPCP.String() {
			t.Errorf("PCP, %s: %q, want %q", tc.name, got, tc.wPCP)
		}
		testOverrideDialPort = 0
	}
}

// Of what the protocols say, the most telling counts, whoever is first.
func TestManager_MostTellingReason(t *testing.T) {
	silent := errors.New("natpmp: no response from gateway after 9 attempts")
	byRank := []error{ // from the least telling
		silent,
		because(whyNoGateway, errors.New("no default route")),
		&soapErr{HTTPStatus: 500, Code: 501},
		&soapErr{HTTPStatus: 500, Code: 606},
		errPortRefused,
		because(whySamePort, errors.New("724")),
		because(whyNoPublicAddr, errors.New("0.0.0.0")),
	}
	for i, more := range byRank {
		for _, less := range byRank[:i+1] {
			for _, clients := range [][]Client{{failing(more), failing(less)}, {failing(less), failing(more)}} {
				m := New(silentLogger(), 4242, "node")
				m.SetClients(clients)
				_, _, _, err := m.probe(context.Background())
				if got := whyOf(err); got != whyOf(more) {
					t.Errorf("%v and %v: %q", less, more, got)
				}
			}
		}
	}
	m := New(silentLogger(), 4242, "node")
	m.SetClients(nil)
	if _, _, _, err := m.probe(context.Background()); whyOf(err) != whySilent {
		t.Errorf("without a protocol: %v", err)
	}
}

// A probe that runs out of time still knows what the router had said, and does
// not wait for a protocol that hangs.
func TestManager_ReasonOfAProbeThatTimesOut(t *testing.T) {
	r := newRouter("203.0.113.7")
	r.taken[OutsidePorts("node")[0]] = "other:4242"
	hang := make(chan struct{})
	defer close(hang)
	m := New(silentLogger(), 4242, "node")
	m.probeTimeout = 50 * time.Millisecond
	m.SetClients([]Client{
		slowAfterFirst{r.from("me"), new(int)},
		&stubClient{name: "hangs", mapFn: func(uint16) (netip.AddrPort, time.Duration, error) {
			<-hang
			return netip.AddrPort{}, 0, errors.New("late")
		}},
	})
	start := time.Now()
	_, _, _, err := m.probe(context.Background())
	if whyOf(err) != whyAnswered {
		t.Errorf("%v: %q", err, whyOf(err))
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the probe took %s", d)
	}
}

// slowAfterFirst answers one request, and no more.
type slowAfterFirst struct {
	Client
	n *int
}

func (c slowAfterFirst) Map(ctx context.Context, in, out uint16) (netip.AddrPort, time.Duration, error) {
	if *c.n++; *c.n > 1 {
		<-ctx.Done()
		return netip.AddrPort{}, 0, ctx.Err()
	}
	return c.Client.Map(ctx, in, out)
}

func TestManager_ReasonIsLoggedWhenItChanges(t *testing.T) {
	l, lines := recorded(logrus.InfoLevel)
	r, ports := newRouter("203.0.113.7"), OutsidePorts("node")
	refuse := func(yes bool) {
		r.lock(func() {
			clear(r.taken)
			for _, p := range ports {
				if yes {
					r.taken[p] = "other:4242"
				}
			}
		})
	}
	var mu sync.Mutex
	probes, silent := 0, false
	set := func(s bool) { mu.Lock(); silent = s; mu.Unlock() }
	count := func() int { mu.Lock(); defer mu.Unlock(); return probes }
	more := func() { // than one whole probe from now
		t.Helper()
		n := count()
		eventually(t, "more probes", func() bool { return count() > n+3 })
	}
	refuse(true)
	m := New(l, 4242, "node")
	if addr, reason := m.Status(); addr.IsValid() || reason != "" {
		t.Errorf("before the first probe: %v, %q", addr, reason)
	}
	got := watched(t, m, func() []Client {
		mu.Lock()
		defer mu.Unlock()
		probes++
		if silent { // the numbers differ each time
			return []Client{failing(fmt.Errorf("no response after %d attempts at %s", probes, time.Now()))}
		}
		return []Client{r.from("me")}
	})
	logged := func(w why, want int) {
		t.Helper()
		if n := lines.with(w.String()); len(n) != want {
			t.Errorf("%q is logged %d times, want %d: %q", w, len(n), want, n)
		}
	}
	status := func(w why) {
		t.Helper()
		eventually(t, w.String(), func() bool { _, reason := m.Status(); return reason == w.String() })
	}

	status(whyAllRefused)
	more()
	logged(whyAllRefused, 1)

	set(true)
	status(whySilent)
	more()
	logged(whySilent, 1)

	set(false)
	status(whyAllRefused)
	more()
	logged(whyAllRefused, 2)

	refuse(false)
	addr := next(t, got).cur
	if now, reason := m.Status(); now != addr || reason != "" {
		t.Errorf("with a port: %v, %q", now, reason)
	}

	refuse(true) // after a success the same reason is news
	m.ReProbe()
	next(t, got)
	status(whyAllRefused)
	more()
	logged(whyAllRefused, 3)
	m.Stop()
	if all := lines.with("no outside port"); len(all) != 4 {
		t.Errorf("%d lines, want 4: %q", len(all), all)
	}
}

// A failed renewal keeps the address, and has a warning of its own.
func TestManager_FailedRenewalIsNoReason(t *testing.T) {
	l, lines := recorded(logrus.InfoLevel)
	r := newRouter("203.0.113.7")
	m := New(l, 4242, "node")
	got := make(chan change, 4)
	m.minRefresh = 100 * time.Millisecond
	m.SetClients([]Client{shortLease{r.from("me")}})
	m.OnChange(func(old, cur netip.AddrPort) { got <- change{old, cur} })
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	addr := next(t, got).cur
	r.lock(func() { r.err = errPortRefused })
	eventually(t, "a failed renewal", func() bool { return len(lines.with("refresh failed;")) == 1 })
	if now, reason := m.Status(); now != addr || reason != "" {
		t.Errorf("after one failed renewal: %v, %q", now, reason)
	}
	if n := lines.with("no outside port"); len(n) != 0 {
		t.Errorf("logged %q", n)
	}
}

func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"":                                "",
		"plain, ünï":                      "plain, ünï",
		"a\r\nlevel=error msg=forged\tb":  "a level=error msg=forged b",
		"\x1b[2J\x1b]0;title\x07x":        "[2J ]0;title x",
		"a\u009bb\u202ec\u200bd\x00e":     "a b c d e",
		"bad \xff\xfe utf-8":              "bad utf-8",
		strings.Repeat("ü", maxText):      strings.Repeat("ü", maxText),
		strings.Repeat("ü", maxText+1):    strings.Repeat("ü", maxText) + "…",
		strings.Repeat("x", 1<<20) + "\n": strings.Repeat("x", maxText) + "…",
	} {
		if got := CleanText(in); got != want || !printable(got) {
			t.Errorf("%.40q became %q, want %q", in, got, want)
		}
	}
}

// What the router writes does not get into the reason, and into the log only
// in one short line.
func TestManager_HostileRouterText(t *testing.T) {
	l, lines := recorded(logrus.DebugLevel)
	evil := "\x1b[2J\nlevel=error msg=forged\u202e" + strings.Repeat("A", 1<<19)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, "<errorCode>501</errorCode><errorDescription>%s</errorDescription>", evil)
	}))
	defer srv.Close()
	c := NewUPnP()
	c.service = &upnpService{ControlURL: srv.URL}
	m := New(l, 4242, "node")
	watched(t, m, func() []Client { return []Client{c} })
	var reason string
	eventually(t, "a reason", func() bool { _, reason = m.Status(); return reason != "" })
	m.Stop()
	if reason != whyAnswered.String() {
		t.Errorf("reason %q", reason)
	}
	all := lines.with("")
	if len(lines.with("501")) < 2 { // debug: the protocol; info: the reason
		t.Errorf("the router's error is not logged: %q", all)
	}
	for _, line := range all {
		if !printable(line) || utf8.RuneCountInString(line) > 500 {
			t.Errorf("logged %d characters: %.300q", utf8.RuneCountInString(line), line)
		}
	}
}
