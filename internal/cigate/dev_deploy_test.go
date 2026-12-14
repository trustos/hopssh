package cigate

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// devDeployScript is the script behind make dev-deploy.
const devDeployScript = "scripts/dev-deploy.sh"

// devDeployDryRun runs the dev deploy with DRY_RUN=1 and the given settings, and
// with sudo, make, ssh and scp replaced by fakes that log each call. It returns
// what the script printed and what the fakes logged, which a dry run must leave
// empty. The script must have a dry run: without one it would build, sign and
// restart the agent, so the test refuses to run it.
func devDeployDryRun(t *testing.T, settings ...string) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the dev deploy is a macOS script")
	}
	script := filepath.Join(repoRoot(t), filepath.FromSlash(devDeployScript))
	src, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "DRY_RUN") {
		t.Fatalf("%s has no DRY_RUN mode, so this test does not run it", devDeployScript)
	}

	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	for _, name := range []string{"sudo", "make", "ssh", "scp"} {
		fake := "#!/bin/sh\necho \"" + name + " $*\" >> '" + calls + "'\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The environment without the deploy's own settings, so the host's are not used.
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "LAPTOP_") || strings.HasPrefix(name, "SKIP_") || name == "DRY_RUN" || name == "PATH" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "DRY_RUN=1")
	env = append(env, settings...)

	cmd := exec.Command("bash", script)
	cmd.Dir = repoRoot(t)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	logged, _ := os.ReadFile(calls)
	return string(out), string(logged)
}

// section returns what the dry run printed under header, up to the next step.
func section(t *testing.T, out, header string) string {
	t.Helper()
	i := strings.Index(out, header)
	if i < 0 {
		t.Fatalf("the dry run printed no %q:\n%s", header, out)
	}
	rest := out[i+len(header):]
	if j := strings.Index(rest, "\n==> "); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// A deploy replaces the installed agent by renaming a signed copy over it, on
// this Mac and on the other one, in the install script's order (distribution.go):
// the copy, the signature, the rename, then the restart. Nothing is copied onto
// the installed file. A dry run prints these steps and runs none of them.
func TestDevDeployReplacesTheAgentByRename(t *testing.T) {
	out, logged := devDeployDryRun(t, "LAPTOP_HOST=laptop.example.invalid")
	if logged != "" {
		t.Fatalf("a dry run ran commands:\n%s", logged)
	}
	// The other Mac's header names the host alone: LAPTOP_USER is unset here.
	blocks := []struct {
		name, header string
		steps        []string
	}{
		{"this Mac", "==> Deploying to this Mac", []string{
			"sudo /usr/bin/ditto --noextattr hop-agent /usr/local/bin/hop-agent.new",
			"sudo codesign --force --sign - /usr/local/bin/hop-agent.new",
			"sudo mv -f /usr/local/bin/hop-agent.new /usr/local/bin/hop-agent",
			"sudo launchctl kickstart -k system/com.hopssh.agent",
		}},
		{"the other Mac", "==> Deploying to laptop.example.invalid", []string{
			"sudo /bin/cp /tmp/hop-agent /usr/local/bin/hop-agent.new",
			"sudo codesign --force --sign - /usr/local/bin/hop-agent.new",
			"sudo mv -f /usr/local/bin/hop-agent.new /usr/local/bin/hop-agent",
			"sudo launchctl kickstart -k system/com.hopssh.agent",
		}},
	}
	for _, b := range blocks {
		text := section(t, out, b.header)
		pos := 0
		for _, step := range b.steps {
			i := strings.Index(text[pos:], step)
			if i < 0 {
				t.Errorf("%s: want the step %q after the ones before it:\n%s", b.name, step, text)
				break
			}
			pos += i + len(step)
		}
	}
	direct := regexp.MustCompile(`(?m)\b(cp|ditto)\b.*\s/usr/local/bin/hop-agent$`)
	if m := direct.FindString(out); m != "" {
		t.Errorf("the deploy copies onto the installed agent, a running file (2026-12-14 incident): %q", m)
	}
}

// The script names no machine of ours: no address in it, and no default for the
// other Mac's host or user, which come from the environment (LAPTOP_HOST,
// LAPTOP_USER).
func TestDevDeployNamesNoMachineOfOurs(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(repoRoot(t), filepath.FromSlash(devDeployScript)))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*regexp.Regexp{
		regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`),
		regexp.MustCompile(`LAPTOP_(HOST|USER):-[^}]`),
	} {
		if m := bad.FindString(string(src)); m != "" {
			t.Errorf("%s names a machine of ours (%q): take it from the environment", devDeployScript, m)
		}
	}
}

// Without LAPTOP_HOST the other Mac is not reached: no scp and no ssh.
func TestDevDeployDoesNotReachTheOtherMacUnlessNamed(t *testing.T) {
	out, logged := devDeployDryRun(t)
	if logged != "" {
		t.Fatalf("a dry run ran commands:\n%s", logged)
	}
	if n := strings.Count(out, "==> Deploying to "); n != 1 {
		t.Errorf("with no LAPTOP_HOST the deploy has %d targets, want 1 (this Mac):\n%s", n, out)
	}
	if strings.Contains(out, "scp ") || strings.Contains(out, "ssh ") {
		t.Errorf("with no LAPTOP_HOST the deploy still reaches another machine:\n%s", out)
	}
}
