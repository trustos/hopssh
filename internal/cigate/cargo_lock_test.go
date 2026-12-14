package cigate

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// The desktop app's Rust crates are locked. Cargo.lock is committed, every cargo
// or tauri build or test takes the crates it names or fails (--locked), and the
// audit checks that same file. So a pull request that changes Cargo.toml without
// the lock fails the desktop job, and what the audit checks is what the
// installers link. The text is read the way the tool reads it: workflow steps
// through their YAML, package.json through its JSON, the rest line by line.

// cargoRun matches a cargo or tauri command that resolves crates: a build, a
// test, a check or a run, or another subcommand that takes the crates (metadata,
// fetch, clippy, tree, doc, vendor, bench), and the Tauri CLI's build and dev. A
// full cargo metadata rewrites a stale lock, so it is held to --locked too.
var cargoRun = regexp.MustCompile(`\b(cargo\s+(build|test|check|run|bench|clippy|doc|fetch|metadata|tree|vendor)|tauri\s+(build|dev))\b`)

// lockWriter matches a command that writes a lock file. The desktop audit and
// the builds take the committed lock, so none may make one.
var lockWriter = regexp.MustCompile(`generate-lockfile|cargo\s+update\b`)

var (
	continuation = regexp.MustCompile(`\\\n`)
	separator    = regexp.MustCompile(`&&|\|\||;|\|`)
	// quoted text is a message, not a command: an echo that says "tauri build"
	// runs nothing.
	quoted = regexp.MustCompile(`"[^"\n]*"|'[^'\n]*'`)
)

// unlockedCargoRuns returns the commands of text that resolve crates without
// --locked. A comment is skipped; a line that ends in a backslash continues on
// the next; a command ends at &&, ||, ; or |; quoted text is not a command.
func unlockedCargoRuns(text string) []string {
	var out []string
	for _, line := range strings.Split(continuation.ReplaceAllString(text, " "), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, seg := range separator.Split(quoted.ReplaceAllString(line, ""), -1) {
			if cargoRun.MatchString(seg) && !strings.Contains(seg, "--locked") {
				out = append(out, strings.TrimSpace(seg))
			}
		}
	}
	return out
}

// desktopLockSources are the texts that build or test the desktop app's Rust
// crates, by file: each one is scanned, and each must hold a locked command, so
// that the scan does reach it.
func desktopLockSources(t *testing.T) map[string]string {
	t.Helper()
	root := repoRoot(t)
	src := map[string]string{}
	workflows, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yml"))
	if err != nil || len(workflows) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	for _, path := range workflows {
		name := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		var runs []string
		for _, j := range readWorkflow(t, filepath.Base(path)).Jobs {
			for _, st := range j.Steps {
				runs = append(runs, st.Run)
			}
		}
		src[name] = strings.Join(runs, "\n")
	}
	src["Makefile"] = strings.Join(makefile(t), "\n")
	scripts, err := filepath.Glob(filepath.Join(root, "scripts", "*.sh"))
	if err != nil {
		t.Fatal(err)
	}
	desktopScripts, err := filepath.Glob(filepath.Join(root, "clients", "desktop", "scripts", "*.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append(scripts, desktopScripts...) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		src[filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))] = string(b)
	}
	b, err := os.ReadFile(filepath.Join(root, "clients", "desktop", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		t.Fatalf("parse package.json: %v", err)
	}
	var npm []string
	for _, s := range pkg.Scripts {
		npm = append(npm, s)
	}
	src["clients/desktop/package.json"] = strings.Join(npm, "\n")
	return src
}

// TestDesktopBuildsAndTestsUseTheLock: every cargo and tauri build or test in the
// workflows, the Makefile and the scripts takes the committed lock (--locked), and
// nothing in them writes a lock. Each file that builds the desktop app holds at
// least one such command, so the scan reaches it.
func TestDesktopBuildsAndTestsUseTheLock(t *testing.T) {
	src := desktopLockSources(t)
	for name, text := range src {
		for _, cmd := range unlockedCargoRuns(text) {
			t.Errorf("%s runs %q without --locked: the build would take crates the committed Cargo.lock does not name", name, cmd)
		}
		if lockWriter.MatchString(text) {
			t.Errorf("%s writes a lock (generate-lockfile or cargo update): the builds and the audit take the committed Cargo.lock", name)
		}
	}
	for _, name := range []string{
		".github/workflows/ci.yml",
		".github/workflows/build-main.yml",
		".github/workflows/release-desktop.yml",
		"Makefile",
		"clients/desktop/scripts/build-dmg.sh",
		"clients/desktop/package.json",
	} {
		if !cargoRun.MatchString(src[name]) {
			t.Errorf("%s has no cargo or tauri build or test: the scan is not reaching the desktop app's builds there", name)
		}
	}
}

// TestCargoLockIsCommittedAndNotIgnored: the lock is tracked by git, and no
// ignore rule matches it (--no-index: the rules, not the index, decide). Without
// it the builds and the audit would have nothing to take.
func TestCargoLockIsCommittedAndNotIgnored(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs git: CI runs this on Linux and macOS")
	}
	const lock = "clients/desktop/src-tauri/Cargo.lock"
	root := repoRoot(t)
	tracked := exec.Command("git", "ls-files", "--error-unmatch", "--", lock)
	tracked.Dir = root
	if out, err := tracked.CombinedOutput(); err != nil {
		t.Errorf("%s is not tracked by git: commit it (the desktop builds and the audit take it): %v\n%s", lock, err, out)
	}
	ignored := exec.Command("git", "check-ignore", "-q", "--no-index", "--", lock)
	ignored.Dir = root
	err := ignored.Run()
	if err == nil {
		t.Errorf("a .gitignore rule matches %s: the lock must be committed", lock)
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("git check-ignore %s: %v", lock, err)
	}
}

// TestLockedCheckCatchesAMissingFlag: the scan flags a build without --locked, in
// each place a build can be written (a plain command, npm's pass-through, a
// continued line, a chain), and passes the forms the desktop app uses.
func TestLockedCheckCatchesAMissingFlag(t *testing.T) {
	cases := []struct {
		text string
		bad  bool
	}{
		{"cargo test --manifest-path src-tauri/Cargo.toml", true},
		{"cargo test --locked --manifest-path src-tauri/Cargo.toml", false},
		{"npm run tauri build -- --bundles app", true},
		{"npm run tauri build -- --target x --bundles msi,nsis -- --locked", false},
		{"npx tauri build --bundles app", true},
		{"npx tauri build --bundles app -- --locked", false},
		{"npx tauri dev -- --locked", false},
		{"cargo test \\\n  --manifest-path src-tauri/Cargo.toml", true},
		{"cargo test \\\n  --locked --manifest-path src-tauri/Cargo.toml", false},
		{"npx tauri build --bundles app && cargo test", true},
		{"# cargo test, in a comment, is not run", false},
		{`echo "ERROR: not found after tauri build" >&2`, false},
		{"cargo audit --file clients/desktop/src-tauri/Cargo.lock", false},
		{"cargo install cargo-audit --locked --version 0.23.0", false},
		// Each of these resolves the crates and can rewrite the lock.
		{"cargo metadata --format-version 1 --manifest-path src-tauri/Cargo.toml", true},
		{"cargo metadata --locked --format-version 1 --manifest-path src-tauri/Cargo.toml", false},
		{"cargo fetch --manifest-path src-tauri/Cargo.toml", true},
		{"cargo fetch --locked --manifest-path src-tauri/Cargo.toml", false},
		{"cargo clippy --manifest-path src-tauri/Cargo.toml", true},
		{"cargo tree --manifest-path src-tauri/Cargo.toml", true},
		{"cargo doc --manifest-path src-tauri/Cargo.toml", true},
		{"cargo vendor --manifest-path src-tauri/Cargo.toml", true},
	}
	for _, c := range cases {
		got := len(unlockedCargoRuns(c.text)) > 0
		if got != c.bad {
			t.Errorf("unlockedCargoRuns(%q) flags it %v, want %v", c.text, got, c.bad)
		}
	}
	for _, text := range []string{"cargo generate-lockfile --manifest-path x", "cargo update -p tauri"} {
		if !lockWriter.MatchString(text) {
			t.Errorf("%q writes a lock, and the check does not see it", text)
		}
	}
	if lockWriter.MatchString("cargo audit --file clients/desktop/src-tauri/Cargo.lock") {
		t.Error("cargo audit reads the lock and writes none; the check flags it")
	}
}
