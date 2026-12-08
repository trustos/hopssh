//go:build !windows

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// scripts/release-keys.sh makes the two signing keys of the releases and
// keeps them: the secret halves in the owner's vault and in GitHub's secrets,
// the public halves in the checkout. The owner runs it on a Mac, where
// /bin/bash is version 3.2, so this test runs it with /bin/bash too.
//
// Here gh, bw and brew are fakes: the vault is a folder of JSON files, gh
// answers from files and keeps what GitHub is sent, and brew copies the fakes.
// minisign and jq are the real ones, minisign behind a wrapper that logs its
// arguments and keeps a copy of each secret key it reads (the oracle). The
// passwords the fake bw makes are test values. Neither they nor a line of a
// secret key may show in the output, in an argument of a tool, or in a file of
// the sandbox outside the vault: checkLeaks looks after every run. The tests
// skip as root: the script never runs as root, and CI's root job runs the
// root-only tests.

// The fakes write each call, with its arguments, to $FAKE_CALLS: the one log
// of a test, so the order of the calls is the order of its lines. What a call
// sends (its input, or its -f fields) is kept in $FAKE_GITHUB/body, under the
// method and the path: PUT_repos_example_hopssh_environments_release-signing.
// $FAKE_GITHUB/fail names a call, by its arguments, that GitHub refuses.
const fakeKeysGH = `#!/bin/sh
echo "gh $*" >> "$FAKE_CALLS"
if [ -f "$FAKE_GITHUB/fail" ] && [ "$(cat "$FAKE_GITHUB/fail")" = "$*" ]; then
  echo "fake gh: refused: $*" >&2
  exit 1
fi
method=GET jq= input= pos= fields=
while [ $# -gt 0 ]; do
  case "$1" in
    -X) method=$2; shift 2 ;;
    --jq) jq=$2; shift 2 ;;
    --input) input=$2; shift 2 ;;
    -f) fields="$fields$2
"; shift 2 ;;
    --json | --env) shift 2 ;;
    --paginate) shift ;;
    -*) echo "fake gh: unknown flag $1" >&2; exit 64 ;;
    *) pos="$pos $1"; shift ;;
  esac
done
set -- $pos
answer() {
  if [ -n "$jq" ]; then jq -r "$jq" "$1"; else cat "$1"; fi
}
body=$FAKE_GITHUB/body
key=$(printf '%s %s' "$method" "$2" | tr ' /' '__')
case "$1 $2" in
"auth status") [ ! -f "$FAKE_STATE/logged-out" ] ;;
"repo view") answer "$FAKE_STATE/repo.json" ;;
"secret list") answer "$FAKE_STATE/secrets.json" ;;
"secret set") cat > "$FAKE_GITHUB/secret.$3" ;;
"api "*)
  if [ -n "$input" ]; then
    cat > "$body/$key"
  elif [ -n "$fields" ]; then
    printf '%s' "$fields" > "$body/$key"
  fi
  case "$method $2" in
  "GET user") answer "$FAKE_STATE/user.json" ;;
  "GET repos/"*"/environments") answer "$FAKE_STATE/environments.json" ;;
  "GET repos/"*"/environments/release-signing/deployment-branch-policies") answer "$FAKE_STATE/policies.json" ;;
  "POST repos/"*"/environments/release-signing/deployment-branch-policies") ;;
  "PUT repos/"*"/environments/release-signing") ;;
  "GET repos/"*"/environments/release-signing")
    # The environment as GitHub answers after the last PUT: its reviewer is the
    # user whose id the PUT named. Before a PUT there is no such environment.
    put=$body/$(printf 'PUT %s' "$2" | tr ' /' '__')
    if [ ! -f "$put" ]; then
      echo "fake gh: HTTP 404: Not Found" >&2
      exit 1
    fi
    drop=false
    [ -f "$FAKE_STATE/reviewer-dropped" ] && drop=true
    other=false
    [ -f "$FAKE_STATE/reviewer-other" ] && other=true
    jq --argjson drop "$drop" --argjson other "$other" --slurpfile me "$FAKE_STATE/user.json" '{
      protection_rules: [{type: "required_reviewers", reviewers: (if $drop then [] elif $other then [{type: "User", reviewer: {id: 9999, login: "someone-else"}}] else [.reviewers[] | {type: .type, reviewer: {id: .id, login: (if .id == $me[0].id then $me[0].login else "someone-else" end)}}] end)}],
      deployment_branch_policy: .deployment_branch_policy}' "$put" > "$FAKE_GITHUB/env-get.json"
    answer "$FAKE_GITHUB/env-get.json" ;;
  "GET repos/"*"/releases") answer "$FAKE_STATE/releases.json" ;;
  "GET repos/"*"/rulesets") answer "$FAKE_STATE/rulesets.json" ;;
  "POST repos/"*"/rulesets") ;;
  "GET repos/"*) answer "$FAKE_STATE/repo.json" ;;
  *) echo "fake gh: unexpected api call: $method $2" >&2; exit 64 ;;
  esac ;;
*) echo "fake gh: unexpected call: $*" >&2; exit 64 ;;
esac
`

// The vault is $FAKE_STATE/bw. Items are JSON, as bw keeps them, with an id;
// bw delete item moves one to trash/. The password of an item never goes into
// an argument: the script sends the item through bw encode and bw create item.
// Each generated password is also written to the oracle.
const fakeKeysBW = `#!/bin/sh
echo "bw $*" >> "$FAKE_CALLS"
v=$FAKE_STATE/bw
case "$1" in
status) cat "$v/status.json" ;;
config | lock) ;;
login) echo test-session-login ;;
unlock) echo test-session-unlock ;;
generate)
  n=$(($(cat "$v/generated" 2>/dev/null || echo 0) + 1))
  echo "$n" > "$v/generated"
  if [ -f "$v/short" ]; then pw=$(printf 'Pw%03d' "$n"); else pw=$(printf 'Pw%038d' "$n"); fi
  echo "$pw" >> "$FAKE_ORACLE/passwords"
  echo "$pw" ;;
get)
  case "$2" in
  template) cat "$v/template.json" ;;
  item)
    [ -n "$BW_SESSION" ] || { echo "Vault is locked." >&2; exit 1; }
    [ -f "$v/items/$3.json" ] || { echo "Item not found." >&2; exit 1; }
    if [ ! -f "$v/tamper" ]; then
      cat "$v/items/$3.json"
    elif [ "$(cat "$v/tamper")" = notes ]; then
      jq '.notes = "another key"' "$v/items/$3.json"
    else
      jq '.login.password = "another-password"' "$v/items/$3.json"
    fi ;;
  esac ;;
encode) openssl base64 -A ;;
create)
  [ -n "$BW_SESSION" ] || { echo "Vault is locked." >&2; exit 1; }
  n=$(($(cat "$v/creates" 2>/dev/null || echo 0) + 1))
  echo "$n" > "$v/creates"
  [ "$n" != "$(cat "$v/fail-create" 2>/dev/null)" ] || { echo "Failed to create the item." >&2; exit 1; }
  openssl base64 -d -A | jq --arg id "item-$n" '.id = $id' > "$v/items/item-$n.json" || exit 1
  cat "$v/items/item-$n.json" ;;
delete)
  [ -n "$BW_SESSION" ] || { echo "Vault is locked." >&2; exit 1; }
  [ "$2" = item ] && [ -f "$v/items/$3.json" ] || { echo "Item not found." >&2; exit 1; }
  mv "$v/items/$3.json" "$v/trash/" ;;
*) echo "fake bw: unexpected call: $*" >&2; exit 64 ;;
esac
`

// brew installs the fake tools from the store (bitwarden-cli is bw).
const fakeKeysBrew = `#!/bin/sh
echo "brew $*" >> "$FAKE_CALLS"
[ "$1" = install ] || exit 64
shift
for f in "$@"; do
  case "$f" in
  bitwarden-cli) cp "$FAKE_STORE/bw" "$FAKE_BIN/bw" ;;
  gh | jq | minisign) cp "$FAKE_STORE/$f" "$FAKE_BIN/$f" ;;
  *) echo "fake brew: no formula $f" >&2; exit 1 ;;
  esac
done
`

// keysTemplate is what bw get template item prints.
const keysTemplate = `{"organizationId":null,"collectionIds":null,"folderId":null,"type":1,"name":"Item name","notes":"Some notes about this item.","favorite":false,"fields":[],"login":{"uris":[],"username":"jdoe","password":"myp@ssword","totp":null},"secureNote":null,"card":null,"identity":null,"reprompt":0}`

// signingKeys: the two keys, the GitHub secret of each (its password is the
// same name with _PASSWORD), and the public half the script copies.
var signingKeys = []struct{ name, secret, pub string }{
	{"hopssh-release", "HOPSSH_RELEASE_KEY", "internal/selfupdate/keys/hopssh-release.pub"},
	{"hopssh-desktop", "HOPSSH_DESKTOP_KEY", "clients/desktop/src-tauri/updater.pub"},
}

// logged is a wrapper that logs its arguments, then runs the real tool at path.
func logged(name, path string) string {
	return "#!/bin/sh\necho \"" + name + " $*\" >> \"$FAKE_CALLS\"\nexec '" + path + "' \"$@\"\n"
}

// minisignWrapper logs each call, then runs the real minisign at path, unless
// a call matches fail (a case pattern over the arguments, such as *" -V "*). A
// secret key a call names with -s is copied to the oracle after the call: the
// list of what must not leak, kept outside the sweep.
func minisignWrapper(path, fail string) string {
	if fail == "" {
		fail = `*" no-such-call "*`
	}
	return `#!/bin/sh
echo "minisign $*" >> "$FAKE_CALLS"
rc=0
case " $* " in
` + fail + `) rc=1 ;;
*) '` + path + `' "$@" || rc=$? ;;
esac
prev=
for a in "$@"; do
  if [ "$prev" = -s ] && [ -f "$a" ]; then cat "$a" >> "$FAKE_ORACLE/secret-keys"; fi
  prev=$a
done
exit $rc
`
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// linkSystemTools links the tools of /bin and /usr/bin into dir, except the
// ones the tests install or remove. The script's PATH is then the sandbox's
// own tools and the system's others, and nothing else: a jq in /usr/bin would
// otherwise stay on the PATH when a test removes the one in the sandbox.
func linkSystemTools(t *testing.T, dir string) {
	t.Helper()
	skip := map[string]bool{"minisign": true, "jq": true, "gh": true, "bw": true, "brew": true}
	for _, src := range []string{"/bin", "/usr/bin"} {
		entries, err := os.ReadDir(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if skip[e.Name()] {
				continue
			}
			link := filepath.Join(dir, e.Name())
			if _, err := os.Lstat(link); err == nil {
				continue
			}
			if err := os.Symlink(filepath.Join(src, e.Name()), link); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// keysSandbox is a checkout, the tools the script finds in its PATH, and the
// state of the fakes. Everything the test makes is below root.
type keysSandbox struct {
	t         *testing.T
	root      string
	repo      string // the checkout the script runs in
	bin       string // the tools the script's PATH has that the tests install or remove
	sys       string // links to the system's other tools
	store     string // the tools brew installs, copied into bin
	state     string // HOME: gh's answers, and the vault in its bw folder
	github    string // what GitHub was sent, and the failures it is told to refuse
	oracle    string // the passwords and secret keys the run made
	tmp       string // TMPDIR: the script's folder, which must be empty after it
	callsFile string
	minisign  string // the real minisign, for the signature checks
}

// newKeysSandbox makes a checkout with every tool installed. The tests remove
// or add some of them. It skips the test when minisign or jq is missing (and
// fails when CI is set), and when run as root.
func newKeysSandbox(t *testing.T) *keysSandbox {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the script never runs as root; the root job tests root-only code")
	}
	tools := map[string]string{}
	for _, name := range []string{"minisign", "jq"} {
		p, err := exec.LookPath(name)
		if err != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("%s is needed: CI installs it", name)
			}
			t.Skipf("%s is not installed", name)
		}
		tools[name] = p
	}
	root := t.TempDir()
	s := &keysSandbox{
		t:         t,
		root:      root,
		repo:      filepath.Join(root, "repo"),
		bin:       filepath.Join(root, "bin"),
		sys:       filepath.Join(root, "sys"),
		store:     filepath.Join(root, "store"),
		state:     filepath.Join(root, "home"),
		github:    filepath.Join(root, "github"),
		oracle:    filepath.Join(root, "oracle"),
		tmp:       filepath.Join(root, "tmp"),
		callsFile: filepath.Join(root, "calls"),
		minisign:  tools["minisign"],
	}
	for _, d := range []string{s.bin, s.sys, s.store, s.tmp, s.oracle, filepath.Join(s.github, "body"),
		filepath.Join(s.state, "bw", "items"), filepath.Join(s.state, "bw", "trash"),
		filepath.Join(s.repo, "internal", "selfupdate", "keys"),
		filepath.Join(s.repo, "clients", "desktop", "src-tauri")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkSystemTools(t, s.sys)
	writeFile(t, filepath.Join(s.store, "gh"), fakeKeysGH, 0o755)
	writeFile(t, filepath.Join(s.store, "bw"), fakeKeysBW, 0o755)
	writeFile(t, filepath.Join(s.store, "brew"), fakeKeysBrew, 0o755)
	writeFile(t, filepath.Join(s.store, "minisign"), minisignWrapper(tools["minisign"], ""), 0o755)
	writeFile(t, filepath.Join(s.store, "jq"), logged("jq", tools["jq"]), 0o755)
	s.install("gh", "bw", "minisign", "jq")

	s.repoAdmin(true)
	s.answer("user.json", map[string]any{"login": "owner", "id": 4242})
	s.answer("environments.json", map[string]any{"environments": []map[string]string{{"name": env}}})
	s.answer("policies.json", map[string]any{"branch_policies": []any{}})
	s.answer("rulesets.json", []any{})
	s.answer("secrets.json", []any{})
	s.releases("hop-agent-linux-amd64", "SHA256SUMS", "install.sh")
	writeFile(t, filepath.Join(s.state, "bw", "template.json"), keysTemplate, 0o644)
	s.vault(`{"serverUrl":null,"lastSync":null,"status":"unauthenticated"}`)
	return s
}

// env is the release-signing environment's name, as the script names it.
const env = "release-signing"

// install copies tools from the store into the PATH of the script.
func (s *keysSandbox) install(names ...string) {
	for _, name := range names {
		writeFile(s.t, filepath.Join(s.bin, name), readText(s.t, filepath.Join(s.store, name)), 0o755)
	}
}

// remove takes a tool out of the PATH of the script.
func (s *keysSandbox) remove(name string) {
	if err := os.Remove(filepath.Join(s.bin, name)); err != nil {
		s.t.Fatal(err)
	}
}

// answer sets one of the answers of the fake gh, as JSON, in the home folder.
func (s *keysSandbox) answer(name string, v any) {
	s.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		s.t.Fatal(err)
	}
	writeFile(s.t, filepath.Join(s.state, name), string(b), 0o644)
}

func (s *keysSandbox) repoAdmin(admin bool) {
	s.answer("repo.json", map[string]any{"nameWithOwner": "example/hopssh", "permissions": map[string]bool{"admin": admin}})
}

// releases answers the releases of the repository: one release, with the
// assets named.
func (s *keysSandbox) releases(assets ...string) {
	list := []map[string]string{}
	for _, a := range assets {
		list = append(list, map[string]string{"name": a})
	}
	s.answer("releases.json", []map[string]any{{"tag_name": "v0.11.0", "assets": list}})
}

// setSecrets makes the names of the environment's secrets.
func (s *keysSandbox) setSecrets(names ...string) {
	list := []map[string]string{}
	for _, n := range names {
		list = append(list, map[string]string{"name": n})
	}
	s.answer("secrets.json", list)
}

func (s *keysSandbox) vault(status string) {
	writeFile(s.t, filepath.Join(s.state, "bw", "status.json"), status, 0o644)
}

// failCreate makes the vault refuse its nth item.
func (s *keysSandbox) failCreate(n int) {
	writeFile(s.t, filepath.Join(s.state, "bw", "fail-create"), strconv.Itoa(n), 0o644)
}

// tamper makes the vault answer a different password ("password") or other
// notes ("notes") for each item it is asked for.
func (s *keysSandbox) tamper(mode string) {
	writeFile(s.t, filepath.Join(s.state, "bw", "tamper"), mode, 0o644)
}

// shortPasswords makes the vault generate passwords of 5 characters.
func (s *keysSandbox) shortPasswords() {
	writeFile(s.t, filepath.Join(s.state, "bw", "short"), "", 0o644)
}

func (s *keysSandbox) loggedOut() {
	writeFile(s.t, filepath.Join(s.state, "logged-out"), "", 0o644)
}

// dropReviewer makes GitHub keep the environment without the reviewer.
func (s *keysSandbox) dropReviewer() {
	writeFile(s.t, filepath.Join(s.state, "reviewer-dropped"), "", 0o644)
}

// otherReviewer makes GitHub keep the environment with another user as its
// only reviewer.
func (s *keysSandbox) otherReviewer() {
	writeFile(s.t, filepath.Join(s.state, "reviewer-other"), "", 0o644)
}

// failGitHub makes GitHub refuse the gh call with these arguments.
func (s *keysSandbox) failGitHub(args string) {
	writeFile(s.t, filepath.Join(s.github, "fail"), args, 0o644)
}

// minisignFails puts in the PATH a minisign that fails the calls the case
// pattern matches.
func (s *keysSandbox) minisignFails(pattern string) {
	writeFile(s.t, filepath.Join(s.bin, "minisign"), minisignWrapper(s.minisign, pattern), 0o755)
}

// minisignShortKeyID puts in the PATH a minisign whose -G writes a public key
// with a key id of 15 hex digits, not 16, on its comment line. The key and its
// signatures are the real ones: only that comment line is changed, and the
// secret key is kept for the oracle as minisignWrapper keeps it.
func (s *keysSandbox) minisignShortKeyID() {
	writeFile(s.t, filepath.Join(s.bin, "minisign"), `#!/bin/sh
echo "minisign $*" >> "$FAKE_CALLS"
rc=0
'`+s.minisign+`' "$@" || rc=$?
gen=0
case " $* " in *" -G "*) gen=1 ;; esac
prev=
for a in "$@"; do
  if [ "$prev" = -s ] && [ -f "$a" ]; then cat "$a" >> "$FAKE_ORACLE/secret-keys"; fi
  if [ "$gen" = 1 ] && [ "$prev" = -p ] && [ -f "$a" ]; then
    { echo "untrusted comment: minisign public key 06D6C9F2A7BF947"; tail -n +2 "$a"; } > "$a.new" && mv "$a.new" "$a"
  fi
  prev=$a
done
exit $rc
`, 0o755)
}

// keysRun is one run of the script: the answers it reads, its arguments, and
// environment variables on top of the script's own.
type keysRun struct {
	stdin string
	args  []string
	env   []string
}

type keysResult struct {
	out  string // stdout and stderr together
	code int
}

func (s *keysSandbox) env() []string {
	return []string{
		"PATH=" + s.bin + ":" + s.sys,
		"HOME=" + s.state,
		"TMPDIR=" + s.tmp,
		"FAKE_CALLS=" + s.callsFile,
		"FAKE_STATE=" + s.state,
		"FAKE_GITHUB=" + s.github,
		"FAKE_ORACLE=" + s.oracle,
		"FAKE_BIN=" + s.bin,
		"FAKE_STORE=" + s.store,
	}
}

// run runs the script in the checkout, with /bin/bash, then checks that
// nothing secret leaked (checkLeaks).
func (s *keysSandbox) run(r keysRun) keysResult {
	s.t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "release-keys.sh"))
	if err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", append([]string{script}, r.args...)...)
	cmd.Dir = s.repo
	cmd.Env = append(s.env(), r.env...)
	cmd.Stdin = strings.NewReader(r.stdin)
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		s.t.Fatal(err)
	}
	res := keysResult{out: string(out), code: code}
	s.checkLeaks(res.out)
	return res
}

// calls is the log of the fakes and wrappers, one call a line.
func (s *keysSandbox) calls() []string {
	s.t.Helper()
	b, err := os.ReadFile(s.callsFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		s.t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// callCount counts the calls that are exactly call.
func callCount(calls []string, call string) int {
	n := 0
	for _, c := range calls {
		if c == call {
			n++
		}
	}
	return n
}

// callsStartingWith returns the calls that begin with prefix, in order.
func callsStartingWith(calls []string, prefix string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// callIndexes returns the places of the calls that begin with prefix.
func callIndexes(calls []string, prefix string) []int {
	var out []int
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, i)
		}
	}
	return out
}

// pubFiles is which of the two public halves the checkout has.
func (s *keysSandbox) pubFiles() []string {
	var have []string
	for _, k := range signingKeys {
		if _, err := os.Stat(filepath.Join(s.repo, k.pub)); err == nil {
			have = append(have, k.pub)
		}
	}
	return have
}

// repoFiles lists the files of the checkout, slash-separated, in order.
func (s *keysSandbox) repoFiles() []string {
	s.t.Helper()
	var files []string
	if err := filepath.WalkDir(s.repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, err := filepath.Rel(s.repo, p)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	return files
}

type vaultItem struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Notes string `json:"notes"`
	Login struct {
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"login"`
	Fields []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		Type  int    `json:"type"`
	} `json:"fields"`
}

func (it vaultItem) field(name string) (string, bool) {
	for _, f := range it.Fields {
		if f.Name == name && f.Type == 0 {
			return f.Value, true
		}
	}
	return "", false
}

// vaultItems returns the items the fake vault holds.
func (s *keysSandbox) vaultItems() []vaultItem { return s.itemsIn("items") }

// trashedItems returns the items the fake vault moved to its trash.
func (s *keysSandbox) trashedItems() []vaultItem { return s.itemsIn("trash") }

func (s *keysSandbox) itemsIn(dir string) []vaultItem {
	s.t.Helper()
	files, err := filepath.Glob(filepath.Join(s.state, "bw", dir, "*.json"))
	if err != nil {
		s.t.Fatal(err)
	}
	var items []vaultItem
	for _, f := range files {
		var it vaultItem
		if err := json.Unmarshal([]byte(readText(s.t, f)), &it); err != nil {
			s.t.Fatal(err)
		}
		items = append(items, it)
	}
	return items
}

// githubSecret is the value gh set for a secret of the environment, exactly.
func (s *keysSandbox) githubSecret(name string) string {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.github, "secret."+name))
	if err != nil {
		s.t.Fatalf("GitHub has no secret %s: %v", name, err)
	}
	return string(b)
}

// githubBody is the body GitHub got with the last request method path.
func (s *keysSandbox) githubBody(method, path string) string {
	s.t.Helper()
	name := strings.NewReplacer(" ", "_", "/", "_").Replace(method + " " + path)
	return readText(s.t, filepath.Join(s.github, "body", name))
}

// githubJSON is the JSON body GitHub got with the last request method path.
func (s *keysSandbox) githubJSON(method, path string) map[string]any {
	s.t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s.githubBody(method, path)), &m); err != nil {
		s.t.Fatalf("the body of %s %s is not a JSON object: %v", method, path, err)
	}
	return m
}

// secrets are what must not leave the vault or GitHub: the passwords the fake
// bw made, and the lines of the secret keys minisign read (the oracle).
func (s *keysSandbox) secrets() []string {
	s.t.Helper()
	var out []string
	for _, name := range []string{"passwords", "secret-keys"} {
		b, err := os.ReadFile(filepath.Join(s.oracle, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			s.t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if line != "" && !strings.HasPrefix(line, "untrusted comment:") {
				out = append(out, line)
			}
		}
	}
	return out
}

// checkLeaks fails when a password or a line of a secret key shows in the
// output, in an argument of a tool, or in a file of the sandbox outside the
// vault: the home folder (not the vault's own folder), the temporary folder,
// and the checkout. GitHub's copies are GitHub's, so they are not searched. The
// errors name no secret.
func (s *keysSandbox) checkLeaks(out string) {
	s.t.Helper()
	secrets := s.secrets()
	calls := strings.Join(s.calls(), "\n")
	inOutput, inCalls := false, false
	for _, secret := range secrets {
		inOutput = inOutput || strings.Contains(out, secret)
		inCalls = inCalls || strings.Contains(calls, secret)
	}
	if inOutput {
		s.t.Error("the output shows a password or a line of a secret key")
	}
	if inCalls {
		s.t.Error("an argument of a tool shows a password or a line of a secret key")
	}
	for _, dir := range []string{s.state, s.tmp, s.repo} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p == filepath.Join(s.state, "bw") {
					return filepath.SkipDir
				}
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, secret := range secrets {
				if bytes.Contains(b, []byte(secret)) {
					rel, _ := filepath.Rel(s.root, p)
					s.t.Errorf("%s holds a password or a line of a secret key", filepath.ToSlash(rel))
					break
				}
			}
			return nil
		})
		if err != nil {
			s.t.Fatal(err)
		}
	}
}

// signsAndVerify signs a probe with the key and its password, as the sign
// jobs do, and checks the signature with the public key of the checkout.
func (s *keysSandbox) signsAndVerify(key, password, pub string) {
	s.t.Helper()
	dir := s.t.TempDir()
	keyFile := filepath.Join(dir, "key")
	probe := filepath.Join(dir, "probe")
	sig := probe + ".minisig"
	writeFile(s.t, keyFile, key, 0o600)
	writeFile(s.t, probe, "probe\n", 0o644)
	sign := exec.Command(s.minisign, "-S", "-s", keyFile, "-m", probe, "-x", sig)
	sign.Stdin = strings.NewReader(password + "\n")
	if out, err := sign.CombinedOutput(); err != nil {
		s.t.Fatalf("minisign -S with the GitHub key: %v\n%s", err, out)
	}
	if out, err := exec.Command(s.minisign, "-V", "-p", pub, "-m", probe, "-x", sig).CombinedOutput(); err != nil {
		s.t.Fatalf("the signature does not verify with %s: %v\n%s", pub, err, out)
	}
}

// checkKeys is what a run that made both keys must leave: each key is in the
// vault as GitHub has it, its public half is in the checkout, and it signs and
// verifies. The checkout has the two public halves and nothing else, and the
// temporary folder is empty.
func checkKeys(t *testing.T, s *keysSandbox, res keysResult) {
	t.Helper()
	if res.code != 0 {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
	items := s.vaultItems()
	if len(items) != 2 {
		t.Fatalf("the vault has %d items, want 2", len(items))
	}
	for _, k := range signingKeys {
		pubText := readText(t, filepath.Join(s.repo, k.pub))
		lines := strings.Split(pubText, "\n")
		const comment = "untrusted comment: minisign public key "
		if !strings.HasPrefix(lines[0], comment) {
			t.Fatalf("%s: %q is not a minisign public key", k.pub, lines[0])
		}
		id := strings.TrimPrefix(lines[0], comment)

		var item *vaultItem
		for i := range items {
			if items[i].Login.Username == k.name {
				item = &items[i]
			}
		}
		if item == nil {
			t.Fatalf("the vault has no item for %s", k.name)
		}
		if want := "hopssh " + k.name + " signing key " + id; item.Name != want {
			t.Errorf("item named %q, want %q", item.Name, want)
		}
		password := s.githubSecret(k.secret + "_PASSWORD")
		key := s.githubSecret(k.secret)
		if len(password) != 40 || strings.Contains(password, "\n") {
			t.Errorf("GitHub's %s_PASSWORD is %d bytes with a line break in it, want 40 bytes without one", k.secret, len(password))
		}
		if item.Login.Password != password {
			t.Errorf("the vault's password for %s is not GitHub's", k.name)
		}
		if item.Notes != key {
			t.Errorf("the vault's notes for %s are not GitHub's secret key", k.name)
		}
		for field, want := range map[string]string{
			"public key": lines[1],
			"key id":     id,
			"GitHub":     "environment release-signing: " + k.secret + " and " + k.secret + "_PASSWORD",
		} {
			if got, ok := item.field(field); !ok || got != want {
				t.Errorf("%s: field %q is %q, want %q", k.name, field, got, want)
			}
		}
		s.signsAndVerify(key, password, filepath.Join(s.repo, k.pub))
	}
	want := []string{"clients/desktop/src-tauri/updater.pub", "internal/selfupdate/keys/hopssh-release.pub"}
	if got := s.repoFiles(); !slices.Equal(got, want) {
		t.Errorf("the checkout has %v, want only the two public halves %v", got, want)
	}
	if left, _ := os.ReadDir(s.tmp); len(left) != 0 {
		t.Errorf("the temporary folder has %d entries after the run", len(left))
	}
}

// Success: both keys are made, kept in the vault and in GitHub, and their
// public halves are in the checkout. The vault is written before GitHub, and
// GitHub gets the requests the procedure makes: the environment with its
// reviewer and branch policy, the tag policy, the ruleset, the four secrets.
func TestReleaseKeys_Success(t *testing.T) {
	s := newKeysSandbox(t)
	res := s.run(keysRun{stdin: "\n"}) // the default server; bw asks for the login itself
	checkKeys(t, s, res)
	calls := s.calls()
	for call, n := range map[string]int{
		"bw config server https://vault.bitwarden.com": 1,
		"bw login --raw":               1,
		"bw generate -uln --length 40": 2,
		"bw create item":               2,
		"bw lock":                      1,
		"gh api -X PUT repos/example/hopssh/environments/release-signing --input -":                                          1,
		"gh api -X POST repos/example/hopssh/environments/release-signing/deployment-branch-policies -f name=v* -f type=tag": 1,
		"gh api -X POST repos/example/hopssh/rulesets --input -":                                                             1,
		"gh secret set HOPSSH_RELEASE_KEY --env release-signing":                                                             1,
		"gh secret set HOPSSH_RELEASE_KEY_PASSWORD --env release-signing":                                                    1,
		"gh secret set HOPSSH_DESKTOP_KEY --env release-signing":                                                             1,
		"gh secret set HOPSSH_DESKTOP_KEY_PASSWORD --env release-signing":                                                    1,
	} {
		if got := callCount(calls, call); got != n {
			t.Errorf("%d calls of %q, want %d", got, call, n)
		}
	}
	if got := callsStartingWith(calls, "bw delete item"); len(got) != 0 {
		t.Errorf("a successful run took vault items back: %q", got)
	}
	if got := callsStartingWith(calls, "gh secret list "); len(got) != 1 {
		t.Errorf("%d calls of gh secret list, want 1", len(got))
	}

	// The vault is written, and read back, before the first write to GitHub.
	creates, readbacks := callIndexes(calls, "bw create item"), callIndexes(calls, "bw get item ")
	writes := append(callIndexes(calls, "gh api -X "), callIndexes(calls, "gh secret set ")...)
	if len(creates) != 2 || len(readbacks) != 2 || len(writes) != 7 {
		t.Fatalf("%d vault items, %d readbacks and %d GitHub writes; want 2, 2 and 7 (environment, policy, ruleset, four secrets)",
			len(creates), len(readbacks), len(writes))
	}
	first := slices.Min(writes)
	for _, i := range append(slices.Clone(creates), readbacks...) {
		if i > first {
			t.Errorf("call %d (%s) comes after the first GitHub write (%s)", i, calls[i], calls[first])
		}
	}

	// Among GitHub's writes the environment comes first, then its tag policy
	// and the ruleset that lets only admins move a tag v*. No secret reaches
	// GitHub before both policies are there, so no tag can get the keys
	// unrestricted.
	envPUT := callIndexes(calls, "gh api -X PUT repos/example/hopssh/environments/release-signing --input -")
	tagPolicy := callIndexes(calls, "gh api -X POST repos/example/hopssh/environments/release-signing/deployment-branch-policies")
	ruleset := callIndexes(calls, "gh api -X POST repos/example/hopssh/rulesets")
	secretSets := callIndexes(calls, "gh secret set ")
	if len(envPUT) != 1 || len(tagPolicy) != 1 || len(ruleset) != 1 || len(secretSets) != 4 {
		t.Fatalf("%d environment PUTs, %d tag policies, %d rulesets and %d secrets set; want 1, 1, 1 and 4",
			len(envPUT), len(tagPolicy), len(ruleset), len(secretSets))
	}
	if envPUT[0] > tagPolicy[0] || envPUT[0] > ruleset[0] {
		t.Errorf("the environment is written at call %d, after its tag policy (call %d) or the ruleset (call %d)",
			envPUT[0], tagPolicy[0], ruleset[0])
	}
	for _, i := range secretSets {
		if tagPolicy[0] > i || ruleset[0] > i {
			t.Errorf("call %d (%s) sets a secret before the tag policy (call %d) and the ruleset (call %d) exist",
				i, calls[i], tagPolicy[0], ruleset[0])
		}
	}

	// The requests GitHub got.
	if got := fmt.Sprint(s.githubJSON("PUT", "repos/example/hopssh/environments/release-signing")); got !=
		"map[deployment_branch_policy:map[custom_branch_policies:true protected_branches:false] prevent_self_review:false reviewers:[map[id:4242 type:User]]]" {
		t.Errorf("the environment request is %s", got)
	}
	if got := strings.Fields(s.githubBody("POST", "repos/example/hopssh/environments/release-signing/deployment-branch-policies")); !slices.Equal(got, []string{"name=v*", "type=tag"}) {
		t.Errorf("the tag policy is %q, want name=v* and type=tag", got)
	}
	rs := s.githubJSON("POST", "repos/example/hopssh/rulesets")
	for k, want := range map[string]string{
		"name":          "hopssh release tags",
		"target":        "tag",
		"enforcement":   "active",
		"conditions":    "map[ref_name:map[exclude:[] include:[refs/tags/v*]]]",
		"rules":         "[map[type:creation] map[type:update] map[type:deletion]]",
		"bypass_actors": "[map[actor_id:5 actor_type:RepositoryRole bypass_mode:always]]",
	} {
		if got := fmt.Sprint(rs[k]); got != want {
			t.Errorf("ruleset %s is %s, want %s", k, got, want)
		}
	}
}

// The vault's states. The script never sees the master password: bw asks for
// it. A vault logged in to another server stops the script before it changes
// anything. A vault whose serverUrl is null is logged in to Bitwarden's cloud,
// the default of bw.
func TestReleaseKeys_VaultStates(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string   // what bw status prints
		run    keysRun  // the answers, and the environment
		code   int      // the exit code
		want   []string // calls the script must make
		not    []string // prefixes no call may start with
		out    string   // the output has this
		lock   bool     // bw lock is called: this run logged in or unlocked the vault
	}{
		{
			name:   "unauthenticated: the server is set, then bw logs in",
			status: `{"serverUrl":null,"status":"unauthenticated"}`,
			run:    keysRun{stdin: "https://vault.test/\n"},
			want:   []string{"bw config server https://vault.test", "bw login --raw"},
			not:    []string{"bw unlock"},
			lock:   true,
		},
		{
			name:   "unauthenticated: the default server is Bitwarden's cloud",
			status: `{"serverUrl":null,"status":"unauthenticated"}`,
			run:    keysRun{stdin: "\n"},
			want:   []string{"bw config server https://vault.bitwarden.com", "bw login --raw"},
			out:    "[https://vault.bitwarden.com]",
			lock:   true,
		},
		{
			name:   "locked: bw unlocks it",
			status: `{"serverUrl":"https://vault.test","status":"locked"}`,
			run:    keysRun{stdin: "\n"},
			want:   []string{"bw unlock --raw"},
			not:    []string{"bw login", "bw config"},
			lock:   true,
		},
		{
			name:   "locked, no serverUrl: the default is the cloud, and bw unlocks it",
			status: `{"serverUrl":null,"status":"locked"}`,
			run:    keysRun{stdin: "\n"},
			want:   []string{"bw unlock --raw"},
			not:    []string{"bw login", "bw config"},
			out:    "[https://vault.bitwarden.com]",
			lock:   true,
		},
		{
			name:   "locked, no serverUrl: the EU cloud is accepted too",
			status: `{"serverUrl":null,"status":"locked"}`,
			run:    keysRun{stdin: "https://vault.bitwarden.eu\n"},
			want:   []string{"bw unlock --raw"},
			lock:   true,
		},
		{
			name:   "locked, no serverUrl, another server: stops before the keys",
			status: `{"serverUrl":null,"status":"locked"}`,
			run:    keysRun{stdin: "https://vault.test\n"},
			code:   1,
			out:    "logged in to Bitwarden's cloud, not https://vault.test",
			not:    []string{"bw unlock", "bw login", "bw config", "bw generate", "bw create", "gh api -X", "gh secret set"},
		},
		{
			name:   "unlocked, no serverUrl, with BW_SESSION: that session is used",
			status: `{"serverUrl":null,"status":"unlocked"}`,
			run:    keysRun{stdin: "https://vault.bitwarden.com\n", env: []string{"BW_SESSION=test-session"}},
			want:   []string{"bw create item"},
			not:    []string{"bw unlock", "bw login", "bw config"},
		},
		{
			name:   "unlocked with BW_SESSION set: that session is used",
			status: `{"serverUrl":"https://vault.test/","status":"unlocked"}`,
			run:    keysRun{stdin: "https://vault.test\n", env: []string{"BW_SESSION=test-session"}},
			want:   []string{"bw create item"},
			not:    []string{"bw unlock", "bw login", "bw config"},
		},
		{
			name:   "unlocked without BW_SESSION: bw unlocks it",
			status: `{"serverUrl":"https://vault.test","status":"unlocked"}`,
			run:    keysRun{stdin: "\n"},
			want:   []string{"bw unlock --raw"},
			not:    []string{"bw login", "bw config"},
			lock:   true,
		},
		{
			name:   "logged in to another server: stops before the keys",
			status: `{"serverUrl":"https://other.test","status":"locked"}`,
			run:    keysRun{stdin: "https://vault.test\n"},
			code:   1,
			out:    "bw logout",
			not:    []string{"bw unlock", "bw login", "bw config", "bw generate", "bw create", "gh api -X", "gh secret set"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			s.vault(tc.status)
			res := s.run(tc.run)
			if res.code != tc.code {
				t.Fatalf("exit %d, want %d\n%s", res.code, tc.code, res.out)
			}
			if tc.out != "" && !strings.Contains(res.out, tc.out) {
				t.Errorf("the output does not say %q:\n%s", tc.out, res.out)
			}
			calls := s.calls()
			if n := callCount(calls, "bw lock"); n > 1 || (n == 1) != tc.lock {
				t.Errorf("%d calls of bw lock, want it called: %v", n, tc.lock)
			}
			for _, w := range tc.want {
				if callCount(calls, w) == 0 {
					t.Errorf("no call %q", w)
				}
			}
			for _, p := range tc.not {
				if got := callsStartingWith(calls, p); len(got) != 0 {
					t.Errorf("calls %q: none may start with %q", got, p)
				}
			}
		})
	}
}

// A tool is missing: the script offers to install the ones that are missing
// with Homebrew, asks once, and installs only those, in one brew line.
func TestReleaseKeys_Tools(t *testing.T) {
	for _, tc := range []struct {
		name     string
		remove   []string // the tools that are not installed
		brew     bool     // Homebrew is installed
		stdin    string   // the answers: the Homebrew question, then the server
		code     int      // the exit code (0 unless set)
		out      string   // the output has this
		wantBrew []string // the brew calls, exactly
	}{
		{name: "no Homebrew: bw is named", remove: []string{"bw"}, stdin: "\n", code: 1, out: "Install the Homebrew formulae bitwarden-cli"},
		{name: "no Homebrew: two missing, one line", remove: []string{"minisign", "bw"}, stdin: "\n", code: 1, out: "Install the Homebrew formulae minisign bitwarden-cli"},
		{name: "answer no: nothing is installed", remove: []string{"bw"}, brew: true, stdin: "n\n", code: 1, out: "brew install bitwarden-cli"},
		{name: "end of input is no", remove: []string{"bw"}, brew: true, stdin: "", code: 1, out: "brew install bitwarden-cli"},
		{name: "answer no to two", remove: []string{"minisign", "bw"}, brew: true, stdin: "n\n", code: 1, out: "brew install minisign bitwarden-cli"},
		{name: "answer yes", remove: []string{"bw"}, brew: true, stdin: "y\n\n", wantBrew: []string{"brew install bitwarden-cli"}},
		{name: "Enter is yes", remove: []string{"bw"}, brew: true, stdin: "\n\n", wantBrew: []string{"brew install bitwarden-cli"}},
		{name: "minisign alone", remove: []string{"minisign"}, brew: true, stdin: "\n\n", wantBrew: []string{"brew install minisign"}},
		{name: "gh alone", remove: []string{"gh"}, brew: true, stdin: "\n\n", wantBrew: []string{"brew install gh"}},
		{name: "jq alone", remove: []string{"jq"}, brew: true, stdin: "\n\n", wantBrew: []string{"brew install jq"}},
		{name: "minisign and bw: one question, one line", remove: []string{"minisign", "bw"}, brew: true, stdin: "\n\n", wantBrew: []string{"brew install minisign bitwarden-cli"}},
		{name: "gh and jq: one line", remove: []string{"gh", "jq"}, brew: true, stdin: "\n\n", wantBrew: []string{"brew install gh jq"}},
		{name: "all four", remove: []string{"minisign", "gh", "bw", "jq"}, brew: true, stdin: "\n\n", wantBrew: []string{"brew install minisign gh bitwarden-cli jq"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			for _, name := range tc.remove {
				s.remove(name)
			}
			if tc.brew {
				s.install("brew")
			}
			res := s.run(keysRun{stdin: tc.stdin})
			if res.code != tc.code {
				t.Fatalf("exit %d, want %d\n%s", res.code, tc.code, res.out)
			}
			if tc.out != "" && !strings.Contains(res.out, tc.out) {
				t.Errorf("the output does not say %q:\n%s", tc.out, res.out)
			}
			questions := 0
			if tc.brew {
				questions = 1
			}
			if got := strings.Count(res.out, "Install them with Homebrew?"); got != questions {
				t.Errorf("%d questions about Homebrew, want %d", got, questions)
			}
			got := callsStartingWith(s.calls(), "brew ")
			if strings.Join(got, "|") != strings.Join(tc.wantBrew, "|") {
				t.Errorf("brew calls %q, want %q", got, tc.wantBrew)
			}
		})
	}
}

// A refusal or a failure stops the script. Before the first GitHub write,
// GitHub is untouched and the vault items this run made are taken back; after
// a secret has reached GitHub, the vault keeps them and the message says which
// secrets GitHub has.
func TestReleaseKeys_Failures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(*keysSandbox)
		args    []string
		stdin   string
		out     string   // the output has this
		lock    bool     // bw lock is called: the run had logged in to the vault
		github  bool     // the run reached GitHub's writes
		deletes int      // vault items taken back (bw delete item)
		kept    int      // vault items left in the vault
		sets    int      // gh secret set calls
		not     []string // prefixes no call may start with
	}{
		{
			name:  "the vault does not take the second key",
			setup: func(s *keysSandbox) { s.failCreate(2) },
			stdin: "\n", out: "did not take the hopssh-desktop key", lock: true, deletes: 1,
		},
		{
			name:  "the vault does not take the first key",
			setup: func(s *keysSandbox) { s.failCreate(1) },
			stdin: "\n", out: "did not take the hopssh-release key", lock: true,
		},
		{
			name:  "the vault keeps another password",
			setup: func(s *keysSandbox) { s.tamper("password") },
			stdin: "\n", out: "did not keep the hopssh-release key as sent", lock: true, deletes: 1,
		},
		{
			name:  "the vault keeps other notes",
			setup: func(s *keysSandbox) { s.tamper("notes") },
			stdin: "\n", out: "did not keep the hopssh-release key as sent", lock: true, deletes: 1,
		},
		{
			name: "a public key is already there",
			setup: func(s *keysSandbox) {
				writeFile(s.t, filepath.Join(s.repo, "internal/selfupdate/keys/hopssh-release.pub"), "old\n", 0o644)
			},
			stdin: "\n", out: "already there", not: []string{"bw "},
		},
		{
			name:  "minisign cannot make the key",
			setup: func(s *keysSandbox) { s.minisignFails(`*" -G "*`) },
			stdin: "\n", out: "minisign could not make the hopssh-release key", lock: true,
		},
		{
			name:  "minisign cannot sign with the new key",
			setup: func(s *keysSandbox) { s.minisignFails(`*" -S "*`) },
			stdin: "\n", out: "minisign could not sign with the hopssh-release key", lock: true,
		},
		{
			name:  "minisign does not verify its own signature",
			setup: func(s *keysSandbox) { s.minisignFails(`*" -V "*`) },
			stdin: "\n", out: "the hopssh-release key does not check its own signature", lock: true,
		},
		{
			name:  "bw makes a short password",
			setup: func(s *keysSandbox) { s.shortPasswords() },
			stdin: "\n", out: "bw made a password of 5 characters, not 40", lock: true,
		},
		{
			name:  "gh is not logged in",
			setup: func(s *keysSandbox) { s.loggedOut() },
			stdin: "\n", out: "not logged in", not: []string{"bw "},
		},
		{
			name:  "gh's account is not an admin of the repository",
			setup: func(s *keysSandbox) { s.repoAdmin(false) },
			stdin: "\n", out: "you are not an admin", not: []string{"bw "},
		},
		{
			name:  "not run from a checkout",
			setup: func(s *keysSandbox) { os.RemoveAll(filepath.Join(s.repo, "internal")) },
			stdin: "\n", out: "run it from the root", not: []string{"bw "},
		},
		{
			name:  "not run from a checkout with the desktop app",
			setup: func(s *keysSandbox) { os.RemoveAll(filepath.Join(s.repo, "clients")) },
			stdin: "\n", out: "run it from the root", not: []string{"bw "},
		},
		{
			name:  "the server is not https: refused before bw is asked to configure one",
			stdin: "http://vault.test\n", out: "must be an https:// address",
			not: []string{"bw config", "bw login", "bw unlock", "bw generate", "bw create", "gh api -X", "gh secret set"},
		},
		{
			name: "an argument: usage", args: []string{"DIR"}, out: "usage:",
			not: []string{"bw ", "gh ", "brew "},
		},
		{
			name: "--replace and another argument: usage", args: []string{"--replace", "DIR"}, out: "usage:",
			not: []string{"bw ", "gh ", "brew "},
		},
		{
			name:  "the secrets hold a key: refused without --replace",
			setup: func(s *keysSandbox) { s.setSecrets("HOPSSH_DESKTOP_KEY") },
			stdin: "\n", out: "already hold a key: HOPSSH_DESKTOP_KEY",
			not: []string{"bw ", "gh api -X", "gh secret set"},
		},
		{
			name:  "the environment does not take the reviewer",
			setup: func(s *keysSandbox) { s.dropReviewer() },
			stdin: "\n", out: "did not take owner as its required reviewer",
			lock: true, github: true, deletes: 2,
			not: []string{"gh secret set", "gh api -X POST repos/example/hopssh/rulesets"},
		},
		{
			// The reviewer must be the owner: a login that is some other user's
			// is not the owner's approval, though it is not empty.
			name:  "the environment names another reviewer",
			setup: func(s *keysSandbox) { s.otherReviewer() },
			stdin: "\n", out: "did not take owner as its required reviewer",
			lock: true, github: true, deletes: 2,
			not: []string{"gh secret set", "gh api -X POST repos/example/hopssh/rulesets"},
		},
		{
			name:  "minisign writes a public key whose key id is not 16 hex digits",
			setup: func(s *keysSandbox) { s.minisignShortKeyID() },
			stdin: "\n", out: "no key id in the public key of hopssh-release", lock: true,
			not: []string{"bw create item", "gh api -X", "gh secret set"},
		},
		{
			name: "GitHub refuses the environment",
			setup: func(s *keysSandbox) {
				s.failGitHub("api -X PUT repos/example/hopssh/environments/release-signing --input -")
			},
			stdin: "\n", out: "fake gh: refused", lock: true, github: true, deletes: 2,
		},
		{
			name:  "GitHub refuses the first secret: nothing reached GitHub",
			setup: func(s *keysSandbox) { s.failGitHub("secret set HOPSSH_RELEASE_KEY --env release-signing") },
			stdin: "\n", out: "could not set HOPSSH_RELEASE_KEY", lock: true, github: true, deletes: 2, sets: 1,
		},
		{
			name:  "GitHub refuses the third secret: the vault keeps the items",
			setup: func(s *keysSandbox) { s.failGitHub("secret set HOPSSH_DESKTOP_KEY --env release-signing") },
			stdin: "\n", out: "from this run: HOPSSH_RELEASE_KEY HOPSSH_RELEASE_KEY_PASSWORD. The vault keeps this run's items. Rerun with --replace",
			lock: true, github: true, kept: 2, sets: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			if tc.setup != nil {
				tc.setup(s)
			}
			before := s.pubFiles()
			res := s.run(keysRun{stdin: tc.stdin, args: tc.args})
			if res.code != 1 {
				t.Fatalf("exit %d, want 1\n%s", res.code, res.out)
			}
			if !strings.Contains(res.out, tc.out) {
				t.Errorf("the output does not say %q:\n%s", tc.out, res.out)
			}
			calls := s.calls()
			if n := callCount(calls, "bw lock"); n > 1 || (n == 1) != tc.lock {
				t.Errorf("%d calls of bw lock, want it called: %v", n, tc.lock)
			}
			apiWrites := callsStartingWith(calls, "gh api -X ")
			sets := callsStartingWith(calls, "gh secret set ")
			if reached := len(apiWrites) > 0 || len(sets) > 0; reached != tc.github {
				t.Errorf("GitHub was written: %v, want %v", reached, tc.github)
			}
			if len(sets) != tc.sets {
				t.Errorf("%d gh secret set calls, want %d", len(sets), tc.sets)
			}
			if got := callsStartingWith(calls, "bw delete item"); len(got) != tc.deletes {
				t.Errorf("%d vault items taken back, want %d: %q", len(got), tc.deletes, got)
			}
			if got := len(s.trashedItems()); got != tc.deletes {
				t.Errorf("%d items in the trash of the vault, want %d", got, tc.deletes)
			}
			if got := len(s.vaultItems()); got != tc.kept {
				t.Errorf("%d items in the vault, want %d", got, tc.kept)
			}
			for _, p := range tc.not {
				if got := callsStartingWith(calls, p); len(got) != 0 {
					t.Errorf("calls %q: none may start with %q", got, p)
				}
			}
			if after := s.pubFiles(); strings.Join(after, "|") != strings.Join(before, "|") {
				t.Errorf("the checkout's public halves went from %v to %v", before, after)
			}
			if left, _ := os.ReadDir(s.tmp); len(left) != 0 {
				t.Errorf("the temporary folder has %d entries after the run", len(left))
			}
		})
	}
}

// --replace makes new keys in place of the ones GitHub holds, and only while
// no release is signed with them.
func TestReleaseKeys_Replace(t *testing.T) {
	for _, tc := range []struct {
		name   string
		assets []string // the assets of the one release
		code   int
		out    string // the output has this
	}{
		{name: "no release is signed: the keys are replaced", assets: []string{"hop-agent-linux-amd64", "SHA256SUMS", "install.sh"}},
		{name: "a name that only looks like a signature is no signature", assets: []string{"SHA256SUMS.sig.txt", "sig"}},
		{name: "a release has SHA256SUMS.minisig: refused", assets: []string{"SHA256SUMS", "SHA256SUMS.minisig"},
			code: 1, out: "docs/wiki/decisions/update-signing.md"},
		{name: "a desktop update has a .sig: refused", assets: []string{"hopssh_0.11.0_aarch64.dmg", "hopssh_0.11.0_aarch64.dmg.sig"},
			code: 1, out: "docs/wiki/decisions/update-signing.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			s.setSecrets("HOPSSH_RELEASE_KEY", "HOPSSH_DESKTOP_KEY")
			s.releases(tc.assets...)
			for _, k := range signingKeys {
				writeFile(t, filepath.Join(s.repo, k.pub), "old\n", 0o644)
			}
			res := s.run(keysRun{stdin: "\n", args: []string{"--replace"}})
			if res.code != tc.code {
				t.Fatalf("exit %d, want %d\n%s", res.code, tc.code, res.out)
			}
			if tc.code == 0 {
				checkKeys(t, s, res)
				if got := callsStartingWith(s.calls(), "gh secret set "); len(got) != 4 {
					t.Errorf("%d secrets set, want all four replaced", len(got))
				}
				for _, k := range signingKeys {
					if readText(t, filepath.Join(s.repo, k.pub)) == "old\n" {
						t.Errorf("%s was not replaced", k.pub)
					}
				}
				return
			}
			if !strings.Contains(res.out, tc.out) {
				t.Errorf("the output does not say %q:\n%s", tc.out, res.out)
			}
			calls := s.calls()
			for _, p := range []string{"bw ", "gh api -X ", "gh secret set "} {
				if got := callsStartingWith(calls, p); len(got) != 0 {
					t.Errorf("a signed release, yet calls %q", got)
				}
			}
			for _, k := range signingKeys {
				if got := readText(t, filepath.Join(s.repo, k.pub)); got != "old\n" {
					t.Errorf("%s was replaced", k.pub)
				}
			}
		})
	}
}

// What exists already is kept as it is: the tag policy and the ruleset are not
// made again, and a first run (no environment yet) lists no secrets.
func TestReleaseKeys_Idempotence(t *testing.T) {
	t.Run("the tag policy and the ruleset are there", func(t *testing.T) {
		t.Parallel()
		s := newKeysSandbox(t)
		s.answer("policies.json", map[string]any{"branch_policies": []map[string]string{{"type": "tag", "name": "v*"}}})
		s.answer("rulesets.json", []map[string]any{{"id": 7, "name": "hopssh release tags"}})
		checkKeys(t, s, s.run(keysRun{stdin: "\n"}))
		calls := s.calls()
		for _, p := range []string{
			"gh api -X POST repos/example/hopssh/environments/release-signing/deployment-branch-policies",
			"gh api -X POST repos/example/hopssh/rulesets",
		} {
			if got := callsStartingWith(calls, p); len(got) != 0 {
				t.Errorf("made again: %q", got)
			}
		}
		if got := callCount(calls, "gh api -X PUT repos/example/hopssh/environments/release-signing --input -"); got != 1 {
			t.Errorf("%d environment PUTs, want 1", got)
		}
	})
	t.Run("the environment is not made yet: nothing to list, and the run goes on", func(t *testing.T) {
		t.Parallel()
		s := newKeysSandbox(t)
		s.answer("environments.json", map[string]any{"environments": []any{}})
		checkKeys(t, s, s.run(keysRun{stdin: "\n"}))
		if got := callsStartingWith(s.calls(), "gh secret list"); len(got) != 0 {
			t.Errorf("gh secret list was called for an environment that does not exist: %q", got)
		}
	})
}
