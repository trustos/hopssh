package client

import (
	"os/exec"
	"strings"
	"testing"
)

// The real routing table, read only: the interface of the default route is
// the one route(8) names, and the halves can be read.
func TestDarwinRoutingTable_System(t *testing.T) {
	out, err := exec.Command("route", "-n", "get", "default").Output()
	if err != nil {
		t.Skipf("no default route: %v", err)
	}
	var want string
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), ":"); ok && k == "interface" {
			want = strings.TrimSpace(v)
		}
	}
	if want == "" {
		t.Skip("route(8) names no interface")
	}
	got, err := exitPhysicalInterface("")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("default route by %s, route(8) says %s", got, want)
	}
	if _, _, err := darwinHalves(); err != nil {
		t.Fatal(err)
	}
}
