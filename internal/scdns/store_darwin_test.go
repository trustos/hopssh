//go:build darwin && !ios

package scdns

import (
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// The last one macOS would ever ask, at an address that nobody has: the
// tests below can write it on a Mac in use.
var harmless = Entry{Service: "hopssh-test", Iface: "lo0", Server: netip.MustParseAddr("192.0.2.1"), Order: 2000000000}

// The system's libraries are called for real: the list is one they read, and
// a user's process is refused with the reason.
func TestDynamicStore_System(t *testing.T) {
	s := &dynamicStore{}
	err := s.put(harmless)
	if os.Geteuid() != 0 {
		if err == nil || !strings.Contains(err.Error(), "root") {
			t.Fatalf("without root: %v", err)
		}
		for i := 0; i < 200; i++ { // strings and lists that move or go too early show under the race detector
			_ = s.put(harmless)
			if i%20 == 0 {
				runtime.GC()
			}
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	show := func() string {
		c := exec.Command("scutil")
		c.Stdin = strings.NewReader("show " + entryKey(harmless.Service) + "\n")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if out := show(); !strings.Contains(out, "192.0.2.1") || !strings.Contains(out, "2000000000") {
		t.Errorf("the entry reads:\n%s", out)
	}
	out, err := exec.Command("scutil", "--dns").Output()
	if err != nil || !strings.Contains(string(out), "2000000000") {
		t.Errorf("macOS does not use the order: %v\n%s", err, out)
	}
	if ok, err := s.has(); !ok || err != nil {
		t.Errorf("has: %v, %v", ok, err)
	}
	c := exec.Command("scutil")
	c.Stdin = strings.NewReader("remove " + entryKey(harmless.Service) + "\n")
	_ = c.Run()
	if ok, _ := s.has(); ok {
		t.Error("has: true after another process removed it")
	}
	if err := s.put(harmless); err != nil {
		t.Fatal(err)
	}
	if err := s.drop(harmless.Service); err != nil {
		t.Fatal(err)
	}
	if out := show(); !strings.Contains(out, "No such key") {
		t.Errorf("left behind:\n%s", out)
	}
}

func TestEntryValue(t *testing.T) {
	got := string(entryValue(Entry{Service: "a&b", Iface: "utun4", Server: netip.MustParseAddr("10.42.1.2"), Order: 1}))
	for _, want := range []string{
		"<key>ServerAddresses</key><array><string>10.42.1.2</string></array>",
		"<key>InterfaceName</key><string>utun4</string>",
		"<key>ConfirmedServiceID</key><string>a&amp;b</string>",
		"<key>SupplementalMatchDomains</key><array><string></string></array>",
		"<key>SupplementalMatchOrders</key><array><integer>1</integer></array>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
	if err := (&dynamicStore{}).put(Entry{Service: "x", Order: 1}); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("an entry with no server: %v", err)
	}
}
