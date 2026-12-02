package api

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// GO-2026-6278 (GHSA-w67g-5rqw-f597): every gorilla/websocket release up to
// v1.5.3 picks the frame mask key with math/rand, so a peer on the path can
// predict it and inject frame content. The control plane (internal/api/proxy.go)
// and the agent (cmd/agent/proxy.go) both dial with gorilla, so every masked
// frame they send is exposed. The fix is the master commit d67f41855da4 ("Use
// crypto/rand for mask key"), pinned in go.mod by commit 259a585.
//
// No functional test can see a predictable mask: the round-trips are the same
// with either generator. So this reads the pin, the one go.mod line every
// binary is built from (vendor/ is made from it, and the build refuses a
// vendor/ that differs). Not the test binary's build info: Go 1.26, which CI
// and the releases use, records no dependencies there (1.27 does), so the
// first version of this test passed only on a laptop with 1.27 (2026-12-02).
func TestGorillaWebsocketMasksWithCryptoRand(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	version := ""
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) > 0 && (f[0] == "require" || f[0] == "replace") {
			f = f[1:]
		}
		if len(f) == 0 || f[0] != "github.com/gorilla/websocket" {
			continue
		}
		if strings.Contains(l, "=>") {
			t.Fatalf("go.mod replaces gorilla/websocket (%q): the require line no longer decides which code is built", strings.TrimSpace(l))
		}
		if len(f) >= 2 {
			version = f[1]
		}
	}
	if version == "" {
		t.Fatal("go.mod does not require github.com/gorilla/websocket; the control plane's websocket dialer is not linked")
	}
	if !gorillaMasksWithCryptoRand(version) {
		t.Fatalf("gorilla/websocket %s is built in, and it picks frame mask keys with math/rand "+
			"(GO-2026-6278, GHSA-w67g-5rqw-f597): a peer on the path can predict the mask and inject "+
			"frames into the control plane's dial to an agent's shell (proxy.go). "+
			"Pin the fixed commit d67f41855da4 (crypto/rand masks) or later, as commit 259a585 did.", version)
	}
}

// gorillaPseudoVersion matches the commit time in a pseudo-version such as
// v1.5.4-0.20240701034025-d67f41855da4.
var gorillaPseudoVersion = regexp.MustCompile(`(\d{14})-[0-9a-f]{12}$`)

// gorillaMasksWithCryptoRand reports whether a gorilla/websocket version is the
// fixed master commit (committed 2024-07-01 03:40:25 UTC) or a later one.
// Pseudo-versions are compared by commit time; tagged releases are fixed above v1.5.3.
func gorillaMasksWithCryptoRand(version string) bool {
	if m := gorillaPseudoVersion.FindStringSubmatch(version); m != nil {
		return m[1] >= "20240701034025"
	}
	var major, minor, patch int
	if _, err := fmt.Sscanf(version, "v%d.%d.%d", &major, &minor, &patch); err != nil {
		return false
	}
	return major > 1 || (major == 1 && (minor > 5 || (minor == 5 && patch > 3)))
}
