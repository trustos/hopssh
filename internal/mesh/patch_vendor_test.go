//go:build !windows

package mesh

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These run the patch-vendor target of the real Makefile in a scratch tree:
// two patches over an empty vendor/, and a patch(1) shim first on PATH.
// The shim passes every dry run, as it does for a patch that applies, and
// fails the real apply of the patch that says FAILS HERE, as it does for a
// patch that cannot be written after the check. make must stop at that
// patch. Before November 2026 the apply line had no "|| exit 1", so the
// loop went on past the patch that did not apply, and if a later patch
// applied, make exited 0: the vendored Nebula was not ours, and make said
// it was done.

// runPatchVendor returns make's output, how many real applies the loop
// tried, and make's error. failFirst makes the first patch fail to apply.
func runPatchVendor(t *testing.T, failFirst bool) (string, int, error) {
	t.Helper()
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not found")
	}
	makefile, err := filepath.Abs(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}

	fixture := t.TempDir()
	if err := os.MkdirAll(filepath.Join(fixture, "patches"), 0o755); err != nil {
		t.Fatal(err)
	}
	first := "--- a/x\n+++ b/x\n"
	if failFirst {
		first += "FAILS HERE\n"
	}
	if err := os.WriteFile(filepath.Join(fixture, "patches", "01-first.patch"), []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, "patches", "02-second.patch"), []byte("--- a/y\n+++ b/y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// patch-vendor runs find over these after the loop.
	for _, d := range []string{"vendor/github.com/slackhq/nebula", "vendor/gvisor.dev/gvisor"} {
		if err := os.MkdirAll(filepath.Join(fixture, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	shims := t.TempDir()
	calls := filepath.Join(shims, "calls")
	shim := "#!/bin/sh\n" +
		"case \" $* \" in *\" --dry-run \"*) echo dry-run >> '" + calls + "'; exit 0 ;; esac\n" +
		"echo apply >> '" + calls + "'\n" +
		"if grep -q 'FAILS HERE'; then echo 'patch: write failed' >&2; exit 1; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(shims, "patch"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("make", "-f", makefile, "patch-vendor")
	cmd.Dir = fixture
	cmd.Env = append(os.Environ(), "PATH="+shims+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()

	b, err2 := os.ReadFile(calls)
	if err2 != nil && !os.IsNotExist(err2) {
		t.Fatal(err2)
	}
	return out.String(), strings.Count(string(b), "apply\n"), err
}

// TestMakePatchVendorStopsAtAPatchThatDoesNotApply: a patch whose dry run
// passes and whose real apply fails must stop the loop, so that make does
// not go on to the next patch and report success.
func TestMakePatchVendorStopsAtAPatchThatDoesNotApply(t *testing.T) {
	t.Run("a real apply that fails after a clean dry run stops the loop", func(t *testing.T) {
		out, applies, err := runPatchVendor(t, true)
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("make did not run: %v\n%s", err, out)
		}
		if err == nil {
			t.Fatalf("make patch-vendor went on past patches/01-first.patch, whose real apply exited 1 after a clean dry run, and exited 0: a patch that does not apply was skipped in silence (real applies tried: %d, want 1). The apply line of the Makefile must end in `|| exit 1`.\nmake output:\n%s", applies, out)
		}
		if applies != 1 {
			t.Fatalf("make patch-vendor tried %d real applies after patches/01-first.patch failed to apply; it must stop there (want 1).\nmake output:\n%s", applies, out)
		}
	})

	t.Run("patches that apply all go through", func(t *testing.T) {
		out, applies, err := runPatchVendor(t, false)
		if err != nil {
			t.Fatalf("make patch-vendor failed though both patches apply: %v\nmake output:\n%s", err, out)
		}
		if applies != 2 || !strings.Contains(out, "applied: patches/02-second.patch") {
			t.Fatalf("make patch-vendor did not apply both patches (real applies: %d, want 2).\nmake output:\n%s", applies, out)
		}
	})
}
