package cigate

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// testDirs are where the repository's tests are.
var testDirs = []string{"cmd", "internal", "scripts", "clients"}

// testFuncs returns the top-level tests of the _test.go files under dirs that
// build for goos (any system when goos is ""), each with the file it is in.
// A test file that does not build for goos is left out: it runs nowhere there.
func testFuncs(t *testing.T, goos string, dirs ...string) map[string]string {
	t.Helper()
	ctx := build.Default
	if goos != "" {
		ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = goos, "amd64", true
	}
	root := repoRoot(t)
	found := map[string]string{}
	for _, d := range dirs {
		err := filepath.WalkDir(filepath.Join(root, d), func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() {
				if e.Name() == "node_modules" || e.Name() == "target" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, "_test.go") {
				return nil
			}
			if goos != "" {
				if ok, err := ctx.MatchFile(filepath.Dir(p), e.Name()); err != nil || !ok {
					return err
				}
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			for _, name := range testsIn(t, p) {
				found[name] = filepath.ToSlash(rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

// testsIn returns the names of the top-level tests a Go file declares.
func testsIn(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var names []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || !isTestSignature(fn) {
			continue
		}
		names = append(names, fn.Name.Name)
	}
	return names
}

// isTestSignature reports whether fn is func TestX(t *testing.T).
func isTestSignature(fn *ast.FuncDecl) bool {
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "T"
}

// shardNumbers are the shards the Makefile names (SHARDS): 1 to N, as strings.
func shardNumbers(t *testing.T) []string {
	t.Helper()
	return strings.Fields(makeVar(t, "SHARDS"))
}

// shardLines reads scripts/linux-shards.txt: a shard number and a test name
// on each line.
func shardLines(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "linux-shards.txt"))
	if err != nil {
		t.Fatal(err)
	}
	shardOf := map[string]string{}
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			t.Errorf("scripts/linux-shards.txt line %d: %q, want a shard and a test name", i+1, line)
			continue
		}
		shard, name := f[0], f[1]
		if !slices.Contains(shardNumbers(t), shard) {
			t.Errorf("scripts/linux-shards.txt line %d: shard %q, want one of the Makefile's SHARDS (%s)", i+1, shard, makeVar(t, "SHARDS"))
		}
		if prev, dup := shardOf[name]; dup {
			t.Errorf("%s is in shard %s and in shard %s: it would run twice", name, prev, shard)
		}
		shardOf[name] = shard
	}
	return shardOf
}

// The Linux suite runs in SHARDS shards (Makefile), each on its own machine
// (ci.yml, job test). Every test that builds for Linux is on exactly one line of
// scripts/linux-shards.txt, and no line names a test that is not there: a
// test in two shards runs twice, one in none runs nowhere, and the make flags
// of a shard must name that shard's tests and no others.
func TestLinuxShardsAreTheWholeSuite(t *testing.T) {
	tests := testFuncs(t, "linux", testDirs...)
	shardOf := shardLines(t)
	for name, file := range tests {
		if shardOf[name] == "" {
			t.Errorf("%s (%s) is in no shard: add a line `<shard> %s` to scripts/linux-shards.txt", name, file, name)
		}
	}
	for name, shard := range shardOf {
		if _, ok := tests[name]; !ok {
			t.Errorf("scripts/linux-shards.txt has %s in shard %s, but no test that builds for Linux has that name", name, shard)
		}
	}

	shards := shardNumbers(t)
	for _, sn := range shards {
		s, _ := strconv.Atoi(sn)
		want := map[string]bool{}
		for name, shard := range shardOf {
			if shard == strconv.Itoa(s) {
				want[name] = true
			}
		}
		if len(want) == 0 {
			t.Errorf("shard %d has no tests", s)
			continue
		}
		out, err := makeOut(t, "test-flags", "SHARD="+strconv.Itoa(s))
		if err != nil {
			t.Fatalf("make test-flags SHARD=%d: %v\n%s", s, err, out)
		}
		got := map[string]bool{}
		body, ok := strings.CutPrefix(out, "-run ^(")
		body, ok2 := strings.CutSuffix(body, ")$")
		if !ok || !ok2 {
			t.Fatalf("make test-flags SHARD=%d printed %q, want -run ^(...)$", s, out)
		}
		for _, n := range strings.Split(body, "|") {
			got[n] = true
		}
		for n := range want {
			if !got[n] {
				t.Errorf("shard %d: make's flags leave out %s", s, n)
			}
		}
		for n := range got {
			if !want[n] {
				t.Errorf("shard %d: make's flags name %s, which the file has in another shard", s, n)
			}
		}
	}
	for _, shard := range []string{"0", strconv.Itoa(len(shards) + 1), "x"} {
		if out, err := makeOut(t, "test-flags", "SHARD="+shard); err == nil {
			t.Errorf("SHARD=%s: make passed (%q): a shard that does not exist must stop CI", shard, out)
		}
	}
}

// The shard that installs minisign (ci.yml, job test: its matrix entry with
// minisign set) must hold every release-keys test: those run the real minisign,
// and fail without it.
func TestReleaseKeysTestsRunWhereMinisignIs(t *testing.T) {
	b, err := yaml.Marshal(readJob(t, "ci.yml", "test").Strategy)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Matrix struct {
			Include []map[string]any `yaml:"include"`
		} `yaml:"matrix"`
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	minisignShard := ""
	for _, inc := range s.Matrix.Include {
		if on, _ := inc["minisign"].(bool); on {
			minisignShard = fmt.Sprint(inc["shard"])
		}
	}
	if minisignShard == "" {
		t.Fatal("ci.yml job test installs minisign in no shard")
	}
	shardOf := shardLines(t)
	for name, file := range testFuncs(t, "linux", "internal/api") {
		if file == "internal/api/release_keys_test.go" && shardOf[name] != minisignShard {
			t.Errorf("%s runs the real minisign, and is in shard %s, which does not install it (shard %s does)", name, shardOf[name], minisignShard)
		}
	}
}

// The named lists of the pull request's jobs (MAC_PR_TESTS, MAC_KEYS_TESTS,
// ROOT_TESTS) name tests: a renamed test would drop out of its job without a
// sound.
func TestNamedListsNameRealTests(t *testing.T) {
	all := testFuncs(t, "", testDirs...)
	for _, v := range []string{"MAC_PR_TESTS", "MAC_KEYS_TESTS", "ROOT_TESTS"} {
		for _, n := range strings.Split(makeVar(t, v), "|") {
			if _, ok := all[n]; !ok {
				t.Errorf("%s names %s, which is no test", v, n)
			}
		}
	}
}

// darwinGated returns the tests that a Mac runs differently: a test that
// compares runtime.GOOS with "darwin", and every test of a *_darwin_test.go
// file, each with its file. A file whose macOnlyTests entry is nil only
// relaxes a check on a Mac (cmd/agent's TestE2E_Upgrade), and is left out.
func darwinGated(t *testing.T) map[string]string {
	t.Helper()
	root := repoRoot(t)
	gated := map[string]string{}
	for _, d := range testDirs {
		err := filepath.WalkDir(filepath.Join(root, d), func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() {
				if e.Name() == "node_modules" || e.Name() == "target" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, "_test.go") || strings.Contains(p, "internal/cigate") {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if files, listed := macOnlyTests[rel]; listed && files == nil {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", rel, err)
			}
			darwinFile := strings.Contains(e.Name(), "_darwin")
			for _, d := range f.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || !isTestSignature(fn) {
					continue
				}
				if darwinFile || comparesGOOSWithDarwin(fn.Body) {
					gated[fn.Name.Name] = rel
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return gated
}

// comparesGOOSWithDarwin reports whether a block compares runtime.GOOS with
// the string "darwin".
func comparesGOOSWithDarwin(body *ast.BlockStmt) bool {
	isGOOS := func(x ast.Expr) bool {
		se, ok := x.(*ast.SelectorExpr)
		return ok && se.Sel.Name == "GOOS"
	}
	isDarwin := func(x ast.Expr) bool {
		bl, ok := x.(*ast.BasicLit)
		return ok && bl.Value == `"darwin"`
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		be, ok := n.(*ast.BinaryExpr)
		if ok && ((isGOOS(be.X) && isDarwin(be.Y)) || (isGOOS(be.Y) && isDarwin(be.X))) {
			found = true
		}
		return !found
	})
	return found
}

// A Mac runs the tests only a Mac runs on each pull request that changes what
// they test (ci.yml, the darwin gate), so a Mac-only failure in them shows before
// the merge. The full Mac suite runs after it, each night (nightly.yml) and by
// hand (macos.yml). The Mac jobs of a pull request run three sets: the tests
// only a Mac runs (MAC_PR_TESTS), the macOS install script's branch
// (TestMacInstallScript_*, in MAC_PR_TESTS), and the release-keys tests, which
// run the owner's script under bash on a Mac (MAC_KEYS_TESTS, in darwin-keys).
// Each Mac test of a pull request is in one of the lists, and in one of them only.
func TestDarwinGatedTestsRunOnThePRMacJob(t *testing.T) {
	onMac := strings.Split(makeVar(t, "MAC_PR_TESTS"), "|")
	keys := strings.Split(makeVar(t, "MAC_KEYS_TESTS"), "|")
	for name, file := range darwinGated(t) {
		if !slices.Contains(onMac, name) && !slices.Contains(keys, name) {
			t.Errorf("%s (%s) runs only on a Mac or asks for darwin, and neither MAC_PR_TESTS nor MAC_KEYS_TESTS in the Makefile names it: a Mac-only failure would show after the merge", name, file)
		}
	}
	for name, file := range testFuncs(t, "", testDirs...) {
		macInstall := file == "internal/api/install_script_run_test.go" && strings.HasPrefix(name, "TestMacInstallScript_")
		releaseKeys := file == "internal/api/release_keys_test.go" && strings.HasPrefix(name, "TestReleaseKeys_")
		if macInstall && !slices.Contains(onMac, name) {
			t.Errorf("%s (%s) is one of the tests the Mac job runs, and MAC_PR_TESTS does not name it", name, file)
		}
		if releaseKeys && !slices.Contains(keys, name) {
			t.Errorf("%s (%s) is one of the release-keys tests, and MAC_KEYS_TESTS does not name it: the darwin-keys job would not run it on a Mac", name, file)
		}
	}
	for _, n := range keys {
		if slices.Contains(onMac, n) {
			t.Errorf("%s is in MAC_PR_TESTS and in MAC_KEYS_TESTS: it would run twice on a pull request's Mac", n)
		}
	}
	if !slices.Contains(onMac, "TestE2E_LighthouseAnswers") {
		t.Error("MAC_PR_TESTS has no end-to-end test: the Mac job would not run the tunnels over the Mac's UDP")
	}
}

// The keys job runs the release-keys tests and no other test (MAC_KEYS_TESTS):
// a release-keys test that no list names runs on Linux only, and a name there
// that is not one of them runs nowhere a Mac is asked to.
func TestMacKeysTestsAreTheReleaseKeysTests(t *testing.T) {
	var want []string
	for name, file := range testFuncs(t, "", "internal/api") {
		if file == "internal/api/release_keys_test.go" {
			want = append(want, name)
		}
	}
	got := strings.Split(makeVar(t, "MAC_KEYS_TESTS"), "|")
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("MAC_KEYS_TESTS names %v, want the release-keys tests %v", got, want)
	}
}

// The shard file is written by docs/wiki/raw/ci-speed/assign-shards.py, and its
// header says how to write it again: a line `#   python3 ...`, the command from
// the repository root. Running that command must give the committed file, or the
// next regeneration would move tests without anyone choosing it. The test runs
// the command in a copy of the ci-speed folder laid out as the repository, so
// scripts/linux-shards.txt itself is not written.
func TestLinuxShardsWriteThemselvesAgain(t *testing.T) {
	root := repoRoot(t)
	committed, err := os.ReadFile(filepath.Join(root, "scripts", "linux-shards.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var command []string
	for _, line := range strings.Split(string(committed), "\n") {
		if strings.HasPrefix(line, "#   python3 ") {
			command = strings.Fields(strings.TrimPrefix(line, "#   "))
			break
		}
	}
	if command == nil {
		t.Fatal("scripts/linux-shards.txt has no line `#   python3 ...` saying how to write it again")
	}

	tmp := t.TempDir()
	copyFlatDir(t, filepath.Join(root, "docs", "wiki", "raw", "ci-speed"), filepath.Join(tmp, "docs", "wiki", "raw", "ci-speed"))
	if err := os.MkdirAll(filepath.Join(tmp, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = tmp
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(command, " "), err, out)
	}
	again, err := os.ReadFile(filepath.Join(tmp, "scripts", "linux-shards.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// Line endings aside: on Windows, Python writes text with CRLF and a
	// checkout may hold the file with CRLF; the lines are what must agree.
	lf := func(b []byte) string { return strings.ReplaceAll(string(b), "\r\n", "\n") }
	if lf(again) != lf(committed) {
		t.Errorf("writing scripts/linux-shards.txt again with the command in its header gives a different file: the header's command and the file do not agree")
	}
}

// assign-shards.py needs the packages file the CI run was measured with
// (--calibrate-from). Without it the tool calibrates from its own input, which
// gives other constants and a slower assignment (the 2026-12-15 file: 328 s
// predicted, against 211 s), and a file written that way would pass the guards
// above. The tool refuses to run without the flag.
func TestShardToolNeedsItsCalibration(t *testing.T) {
	cmd := exec.Command("python3", "docs/wiki/raw/ci-speed/assign-shards.py",
		"docs/wiki/raw/ci-speed/linux-test-packages-2026-12-15.tsv", filepath.Join(t.TempDir(), "out.txt"))
	cmd.Dir = repoRoot(t)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("assign-shards.py ran without --calibrate-from:\n%s", out)
	}
	if !strings.Contains(string(out), "--calibrate-from") {
		t.Errorf("assign-shards.py without --calibrate-from fails, but not by naming the flag:\n%s", out)
	}
}

// copyFlatDir copies the files of src (no folders in it) into dst, made if missing.
func copyFlatDir(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			t.Fatalf("%s has a folder %s; copyFlatDir copies files only", src, e.Name())
		}
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
