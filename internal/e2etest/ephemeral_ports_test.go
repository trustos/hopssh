package e2etest

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// ephemeralPorts returns the range the OS gives a client's outgoing connections:
// the range outOfPorts must fill. It is not one range everywhere: Linux's default
// is 32768-60999, macOS's 49152-65535, and Windows' 49152-65535. A fixed range
// left the free ports below 49152 on Linux, so the dial took one and the test
// failed there. Where the OS cannot tell, the Windows and macOS default is used.
func ephemeralPorts() (first, last int) {
	switch runtime.GOOS {
	case "linux":
		if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range"); err == nil {
			if a, z, ok := parsePortRange(string(b)); ok {
				return a, z
			}
		}
	case "darwin":
		out, err := exec.Command("/usr/sbin/sysctl", "-n",
			"net.inet.ip.portrange.first", "net.inet.ip.portrange.last").Output()
		if err == nil {
			if a, z, ok := parsePortRange(string(out)); ok {
				return a, z
			}
		}
	}
	return 49152, 65535
}

// parsePortRange reads two ports, separated by white space: the form of Linux's
// ip_local_port_range ("32768\t60999") and of two sysctl values on their own lines.
func parsePortRange(s string) (first, last int, ok bool) {
	f := strings.Fields(s)
	if len(f) != 2 {
		return 0, 0, false
	}
	a, errA := strconv.Atoi(f[0])
	z, errZ := strconv.Atoi(f[1])
	if errA != nil || errZ != nil || a < 1 || a > z || z > 65535 {
		return 0, 0, false
	}
	return a, z, true
}

func TestParsePortRange(t *testing.T) {
	for _, tc := range []struct {
		in          string
		first, last int
		ok          bool
	}{
		{"32768\t60999\n", 32768, 60999, true}, // Linux's file
		{"49152\n65535\n", 49152, 65535, true}, // two sysctl lines on macOS
		{"", 0, 0, false},
		{"32768\n", 0, 0, false},
		{"60999 32768", 0, 0, false}, // reversed
		{"32768 70000", 0, 0, false}, // past the last port
		{"0 60999", 0, 0, false},     // port 0 is not a range
		{"abc def", 0, 0, false},
	} {
		first, last, ok := parsePortRange(tc.in)
		if first != tc.first || last != tc.last || ok != tc.ok {
			t.Errorf("parsePortRange(%q) = %d, %d, %v; want %d, %d, %v",
				tc.in, first, last, ok, tc.first, tc.last, tc.ok)
		}
	}
}
