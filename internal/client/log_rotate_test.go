//go:build !windows

package client

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tempRotation is the rotation of a log in a temp directory.
func tempRotation(t *testing.T) logRotation {
	t.Helper()
	dir := t.TempDir()
	l := logRotation{
		conf: filepath.Join(dir, "newsyslog.conf"),
		dir:  filepath.Join(dir, "newsyslog.d"),
		log:  filepath.Join(dir, "hop-agent.log"),
	}
	if err := os.Mkdir(l.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return l
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLogRotation_InstallAndUninstall(t *testing.T) {
	l := tempRotation(t)
	if l.ours() {
		t.Error("a rule that is not there is ours")
	}
	writeFile(t, filepath.Join(l.dir, "other.conf"), "# "+l.log+" 644 3 1 * N\n/var/log/other.log 644 5 1000 * J\n")
	if path, err := l.install(); err != nil || path != l.path() {
		t.Fatalf("install: %q, %v", path, err)
	}
	if b, _ := os.ReadFile(l.path()); string(b) != l.rule() {
		t.Errorf("the rule file holds %q", b)
	}
	if !l.ours() {
		t.Error("our rule is not ours")
	}
	if path, err := l.install(); err != nil || path != "" {
		t.Errorf("install again: %q, %v; want nothing written", path, err)
	}

	// The uninstall takes it out, and names it only while it is there.
	prev := systemLogRotation
	systemLogRotation = l
	t.Cleanup(func() { systemLogRotation = prev })
	planned := func() (p []cleanupTarget) {
		for _, c := range uninstallTargetsDarwin() {
			if c.Path == l.path() {
				if c.Category != categoryService {
					t.Errorf("the rule is in category %s", c.Category)
				}
				p = append(p, c)
			}
		}
		return p
	}
	p := planned()
	if len(p) != 1 {
		t.Fatalf("uninstall names the rule %d times, want once", len(p))
	}
	removeTargets(p)
	if _, err := os.Stat(l.path()); !os.IsNotExist(err) {
		t.Errorf("the rule is still there: %v", err)
	}
	if len(planned()) != 0 {
		t.Error("uninstall names a rule that is gone")
	}
	// A file of our name that the user wrote stays.
	writeFile(t, l.path(), l.log+" 644 9 1000 * N\n")
	if len(planned()) != 0 {
		t.Error("uninstall would remove the user's rule")
	}
}

func TestLogRotation_ExistingRuleStays(t *testing.T) {
	for name, c := range map[string]struct {
		file func(logRotation) string
		text func(log string) string
	}{
		"in another file":       {func(l logRotation) string { return filepath.Join(l.dir, "mine.conf") }, func(p string) string { return "\t" + p + " 640 9 1000 * J\n" }},
		"in the main file":      {func(l logRotation) string { return l.conf }, func(p string) string { return "# x\n\n" + p + " 640 9 1000 * J" }},
		"a pattern":             {func(l logRotation) string { return l.conf }, func(p string) string { return filepath.Dir(p) + "/*.log 640 9 1000 * GN\n" }},
		"through /private":      {func(l logRotation) string { return l.conf }, func(p string) string { return "/private" + p + " 640 9 1000 * N\n" }},
		"under our file's name": {logRotation.path, func(p string) string { return p + " 640 9 1000 * N\n" }},
		"ours, commented out":   {logRotation.path, func(p string) string { return rotationRuleMark + "\n# " + p + " 640 9 1000 * N\n" }},
	} {
		l := tempRotation(t)
		file, text := c.file(l), c.text(l.log)
		writeFile(t, file, text)
		if path, err := l.install(); err != nil || path != "" {
			t.Errorf("%s: install: %q, %v; want nothing written", name, path, err)
		}
		if b, _ := os.ReadFile(file); string(b) != text {
			t.Errorf("%s: the file was changed to %q", name, b)
		}
		if files, _ := filepath.Glob(filepath.Join(l.dir, "*")); len(files) > 1 || len(files) == 1 && files[0] != file {
			t.Errorf("%s: files %v", name, files)
		}
	}
}

// The install goes on without the rule; it only has to be told.
func TestLogRotation_CannotWrite(t *testing.T) {
	l := tempRotation(t)
	os.Remove(l.dir)
	if path, err := l.install(); err == nil || path != "" {
		t.Errorf("install without the directory: %q, %v; want an error", path, err)
	}
}

// Tripwires: neither the real install nor the service can run in a test.
func TestLogRotation_Wired(t *testing.T) {
	for file, call := range map[string]string{
		"service.go":              "systemLogRotation.install()",
		"../../cmd/agent/main.go": "client.KeepLogRotated(shutdownCtx)",
	} {
		src, err := os.ReadFile(filepath.FromSlash(file))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(src), call) {
			t.Errorf("%s does not call %s", file, call)
		}
	}
	if !strings.Contains(buildLaunchdPlist(""), "<string>"+systemLogRotation.log+"</string>") {
		t.Error("the service writes to another log than the rule rotates")
	}
}
