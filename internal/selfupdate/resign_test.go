package selfupdate

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// After an update the program at its own path is the downloaded file, whose
// signature is the release's. On macOS a copy or a rename that leaves the
// signature behind is not enough: launchd's AMFI kills the spawned agent at
// every start (exit 69, OS_REASON_CODESIGNING — the 2026-12-10 MBP incident,
// docs/wiki/incidents/2026-12-10-mbp-amfi-signature-lost-on-copy.md). Apply
// re-signs ad-hoc, and a failure there warns instead of failing the update.
//
// TestE2E_Update runs Apply for real, but its "new binary" is text, so
// codesign refuses it and only the warning prints: deleting the whole block
// keeps the suite green. This test reads the source and locks the block.
func TestApply_ResignsTheInstalledBinaryOnDarwin(t *testing.T) {
	b, err := os.ReadFile("selfupdate.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)

	applyAt := strings.Index(src, "func Apply(")
	if applyAt < 0 {
		t.Fatal("no Apply in selfupdate.go")
	}
	rest := src[applyAt:]
	if end := strings.Index(rest[1:], "\nfunc "); end >= 0 {
		rest = rest[:end+1]
	}

	replaceAt := strings.Index(rest, "replaceBinary(tmpPath, currentPath")
	signAt := strings.Index(rest, `exec.Command("codesign", "--force", "--sign", "-", currentPath)`)
	if replaceAt < 0 || signAt < 0 {
		t.Fatalf("Apply must re-sign with `codesign --force --sign -` on currentPath after it replaces the binary (replaceBinary at %d, codesign at %d)", replaceAt, signAt)
	}
	if signAt < replaceAt {
		t.Errorf("the re-sign (at %d) comes before replaceBinary (at %d); it must come after, or it signs the old file", signAt, replaceAt)
	}

	// The re-sign is darwin-only: codesign is not there elsewhere.
	darwinAt := strings.Index(rest, "if runtime.GOOS == \"darwin\"")
	if darwinAt < 0 || darwinAt > signAt {
		t.Errorf("the re-sign is not inside an `if runtime.GOOS == \"darwin\"` block (darwin at %d, codesign at %d)", darwinAt, signAt)
	}

	// Best-effort: a codesign failure warns, it does not fail the update.
	block := rest[darwinAt:]
	if end := strings.Index(block, "restartService(component)"); end >= 0 {
		block = block[:end]
	}
	if strings.Contains(block, "return fmt.Errorf") {
		t.Errorf("a failed re-sign must not fail the update, but the darwin block returns an error:\n%s", block)
	}
	if !strings.Contains(block, "re-sign failed") {
		t.Errorf("a failed re-sign must say so:\n%s", block)
	}
}

// The re-sign is tried against a file codesign accepts, so the command line
// itself is exercised: an ad-hoc signature over a real binary.
func TestAdHocSignsABinary(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("codesign is macOS-only")
	}
	bin := filepath.Join(t.TempDir(), "hop-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("codesign", "--force", "--sign", "-", bin).CombinedOutput()
	if err != nil {
		t.Fatalf("codesign failed: %v: %s", err, out)
	}
	if out, err := exec.Command("codesign", "--verify", bin).CombinedOutput(); err != nil {
		t.Fatalf("the signed binary does not verify: %v: %s", err, out)
	}
}