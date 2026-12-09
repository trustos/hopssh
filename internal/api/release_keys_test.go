//go:build !windows

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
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
[ -z "${BW_CLIENTID+x}${BW_CLIENTSECRET+x}" ] || echo "gh $*" >> "$FAKE_LEAKS"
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
"secret set")
  cat > "$FAKE_GITHUB/secret.$3"
  # With block-secret naming this secret, the call stops once the secret is
  # stored, and writes blocked-secret: the test interrupts it there.
  if [ -f "$FAKE_GITHUB/block-secret" ] && [ "$(cat "$FAKE_GITHUB/block-secret")" = "$3" ]; then
    : > "$FAKE_GITHUB/blocked-secret"; while :; do sleep 1; done
  fi ;;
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
  "PUT repos/"*"/environments/release-signing")
    # With block-env the call stops here and writes blocked: the test interrupts it.
    if [ -f "$FAKE_GITHUB/block-env" ]; then : > "$FAKE_GITHUB/blocked"; while :; do sleep 1; done; fi ;;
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
# block names a call (login, unlock or generate) that stops until the test
# interrupts it: the call writes blocked first.
if [ -f "$v/block" ] && [ "$(cat "$v/block")" = "$1" ]; then : > "$v/blocked"; while :; do sleep 1; done; fi
# Only the API-key login may have the API key in its environment.
[ "$1 ${2-}" = "login --apikey" ] || [ -z "${BW_CLIENTID+x}${BW_CLIENTSECRET+x}" ] || echo "bw $1 ${2-}" >> "$FAKE_LEAKS"
# login_status is the status bw reports after a login: the one the test gives in
# after-login, else the configured server with the state given.
login_status() {
  if [ -f "$v/after-login" ]; then cp "$v/after-login" "$v/status.json"
  else printf '{"serverUrl":"%s","status":"%s"}\n' "$(cat "$v/server")" "$1" > "$v/status.json"; fi
}
case "$1" in
status)
  # status-fail: bw status fails once a login has completed (the vault is no longer
  # unauthenticated): a test of the status call that cleanup makes before it logs out.
  if [ -f "$v/status-fail" ] && ! grep -q '"status":"unauthenticated"' "$v/status.json"; then echo "fake bw: status failed" >&2; exit 1; fi
  cat "$v/status.json" ;;
config) echo "$3" > "$v/server" ;;
lock) ;;
logout)
  # As bw: with nobody logged in it says so, and exits 1. logout-slow: the logout
  # writes logout-started, then takes a moment, so a test can send a second signal
  # while it runs. logout-fail: bw refuses it.
  grep -q '"status":"unauthenticated"' "$v/status.json" && { echo "You are not logged in." >&2; exit 1; }
  if [ -f "$v/logout-slow" ]; then : > "$v/logout-started"; sleep 2; fi
  [ ! -f "$v/logout-fail" ] || { echo "Logout failed." >&2; exit 1; }
  echo '{"serverUrl":null,"status":"unauthenticated"}' > "$v/status.json" ;;
login)
  if [ "${2-}" = --apikey ]; then
    id=no; secret=no
    [ "${BW_CLIENTID-}" = "$(sed -n 1p "$FAKE_ORACLE/api-key")" ] && id=yes
    [ "${BW_CLIENTSECRET-}" = "$(sed -n 2p "$FAKE_ORACLE/api-key")" ] && secret=yes
    echo "apikey id=$id secret=$secret" >> "$v/apikey-env"
    [ "$(cat "$v/login-apikey" 2>/dev/null)" != fail ] || { echo "Username or API key is incorrect." >&2; exit 1; }
    echo "You are logged in!"
    login_status locked
  else
    case "$(cat "$v/login-raw" 2>/dev/null)" in
    no-providers) echo "No providers available for this client." >&2; exit 1 ;;
    fail) echo "Username or password is incorrect." >&2; exit 1 ;;
    empty) login_status unlocked ;;
    *) echo test-session-login; login_status unlocked ;;
    esac
  fi ;;
unlock)
  [ "$(cat "$v/unlock" 2>/dev/null)" != fail ] || { echo "Invalid master password." >&2; exit 1; }
  echo test-session-unlock
  sed 's/"status":"[a-z]*"/"status":"unlocked"/' "$v/status.json" > "$v/status.new" && mv "$v/status.new" "$v/status.json" ;;
generate)
  [ ! -f "$v/generate-fail" ] || { echo "Generation failed." >&2; exit 1; }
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

// keysProbe is loaded by the script's shell before the script (BASH_ENV). Its
// DEBUG trap notes in $FAKE_SHELLVARS each call of bw to unlock that is made
// while the shell still holds the API key variables: the key is dropped after
// the login, so none may be noted. The trap runs in the script's own shell.
const keysProbe = `trap 'case $BASH_COMMAND in *"unlock --raw"*) if [ -n "${client_id+x}${client_secret+x}" ]; then echo "unlock: the shell holds the API key" >> "$FAKE_SHELLVARS"; fi ;; esac' DEBUG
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
	return "#!/bin/sh\necho \"" + name + " $*\" >> \"$FAKE_CALLS\"\n" +
		"[ -z \"${BW_CLIENTID+x}${BW_CLIENTSECRET+x}\" ] || echo \"" + name + "\" >> \"$FAKE_LEAKS\"\n" +
		"exec '" + path + "' \"$@\"\n"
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
[ -z "${BW_CLIENTID+x}${BW_CLIENTSECRET+x}" ] || echo "minisign" >> "$FAKE_LEAKS"
# block-minisign names a call (its first argument, -G for a key) that stops until
# the test interrupts it: the call writes blocked-minisign first.
if [ -f "$FAKE_STATE/block-minisign" ] && [ "$(cat "$FAKE_STATE/block-minisign")" = "$1" ]; then : > "$FAKE_STATE/blocked-minisign"; while :; do sleep 1; done; fi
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
	leaks     string // the tools whose environment had the API key variables
	minisign  string // the real minisign, for the signature checks
	probe     string // BASH_ENV: keysProbe, which notes the API key the shell still holds
	shellVars string // the calls to unlock that the shell made while it held the API key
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
		leaks:     filepath.Join(root, "env-leaks"),
		minisign:  tools["minisign"],
		probe:     filepath.Join(root, "probe.bash"),
		shellVars: filepath.Join(root, "shell-vars"),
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
	writeFile(t, s.probe, keysProbe, 0o644)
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

// apiKey is the API key the run must send, as client_id then client_secret. The
// oracle keeps both, so checkLeaks looks for them. The fake bw compares what it
// gets in its environment with them and records only whether each matched.
func (s *keysSandbox) apiKey(clientID, clientSecret string) {
	writeFile(s.t, filepath.Join(s.oracle, "api-key"), clientID+"\n"+clientSecret+"\n", 0o600)
}

// bwKnob sets one of the knobs of the fake bw: a file in its folder.
func (s *keysSandbox) bwKnob(name, value string) {
	writeFile(s.t, filepath.Join(s.state, "bw", name), value, 0o644)
}

// loginRaw makes the email login of bw fail (no-providers, fail), or succeed
// without a session (empty).
func (s *keysSandbox) loginRaw(mode string) { s.bwKnob("login-raw", mode) }

// apiKeyFails makes the API-key login of bw fail.
func (s *keysSandbox) apiKeyFails() { s.bwKnob("login-apikey", "fail") }

// unlockFails makes bw unlock fail.
func (s *keysSandbox) unlockFails() { s.bwKnob("unlock", "fail") }

// afterLogin sets the status bw reports after a successful login.
func (s *keysSandbox) afterLogin(status string) { s.bwKnob("after-login", status) }

// blockEnvironment makes gh stop at the PUT of the environment: it writes
// $FAKE_GITHUB/blocked and waits until it is signalled.
func (s *keysSandbox) blockEnvironment() {
	writeFile(s.t, filepath.Join(s.github, "block-env"), "", 0o644)
}

// blockSecret makes gh stop once it has stored the secret name: it writes
// blocked-secret, and waits until it is signalled.
func (s *keysSandbox) blockSecret(name string) {
	writeFile(s.t, filepath.Join(s.github, "block-secret"), name, 0o644)
}

// blockMinisign makes minisign stop at the call whose first argument is arg
// (-G makes a key): the call writes blocked-minisign, and waits.
func (s *keysSandbox) blockMinisign(arg string) {
	writeFile(s.t, filepath.Join(s.state, "block-minisign"), arg, 0o644)
}

// bwBlocked and minisignBlocked name the file a call that stopped leaves.
func bwBlocked(s *keysSandbox) string       { return filepath.Join(s.state, "bw", "blocked") }
func minisignBlocked(s *keysSandbox) string { return filepath.Join(s.state, "blocked-minisign") }

// shellHoldsKey lists the calls to unlock that the script's shell made while it
// still held the API key variables (keysProbe notes them).
func (s *keysSandbox) shellHoldsKey() []string {
	s.t.Helper()
	b, err := os.ReadFile(s.shellVars)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		s.t.Fatal(err)
	}
	if strings.TrimSpace(string(b)) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// envLeaks lists the tools whose environment had the API key variables set.
func (s *keysSandbox) envLeaks() []string {
	s.t.Helper()
	b, err := os.ReadFile(s.leaks)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		s.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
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
		"FAKE_LEAKS=" + s.leaks,
		"FAKE_STATE=" + s.state,
		"FAKE_GITHUB=" + s.github,
		"FAKE_ORACLE=" + s.oracle,
		"FAKE_BIN=" + s.bin,
		"FAKE_STORE=" + s.store,
		"BASH_ENV=" + s.probe,
		"FAKE_SHELLVARS=" + s.shellVars,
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

// runInterrupted starts the script in a process group of its own. Its stdin is
// a pipe that stays open after stdin is written, so the script waits at its next
// question. When ready says so (of the output so far), the test sends SIGINT to
// the group and waits for the script to end. The run is checked for leaks, as
// run does.
func (s *keysSandbox) runInterrupted(stdin string, ready func(output string) bool) keysResult {
	return s.runSignalled(stdin, syscall.SIGINT, ready, nil)
}

// runSignalled is runInterrupted with the signal sig. When second is set, sig is
// sent once more after second is true: a signal that lands while the script is
// cleaning up. It is not sent if the script has ended by then.
func (s *keysSandbox) runSignalled(stdin string, sig syscall.Signal, ready func(output string) bool, second func() bool) keysResult {
	s.t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "release-keys.sh"))
	if err != nil {
		s.t.Fatal(err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		s.t.Fatal(err)
	}
	defer inW.Close()
	outPath := filepath.Join(s.root, "interrupted.out")
	outFile, err := os.Create(outPath)
	if err != nil {
		s.t.Fatal(err)
	}
	defer outFile.Close()
	cmd := exec.Command("/bin/bash", script)
	cmd.Dir = s.repo
	cmd.Env = s.env()
	cmd.Stdin = inR
	cmd.Stdout = outFile
	cmd.Stderr = outFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	inR.Close()
	if _, err := io.WriteString(inW, stdin); err != nil {
		s.t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	group := -cmd.Process.Pid
	deadline := time.Now().Add(time.Minute)
	for !ready(readText(s.t, outPath)) {
		select {
		case err := <-ended:
			s.t.Fatalf("the script ended (%v) before the point of the interruption:\n%s", err, readText(s.t, outPath))
		default:
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(group, syscall.SIGKILL)
			s.t.Fatalf("the script did not reach the point of the interruption:\n%s", readText(s.t, outPath))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := syscall.Kill(group, sig); err != nil {
		s.t.Fatal(err)
	}
	var waitErr error
	exited := false
	if second != nil {
		deadline := time.Now().Add(time.Minute)
		for !second() && !exited {
			select {
			case waitErr = <-ended:
				exited = true
			case <-time.After(5 * time.Millisecond):
			}
			if !exited && time.Now().After(deadline) {
				_ = syscall.Kill(group, syscall.SIGKILL)
				s.t.Fatalf("the point of the second signal was not reached:\n%s", readText(s.t, outPath))
			}
		}
		if !exited {
			if err := syscall.Kill(group, sig); err != nil {
				s.t.Fatal(err)
			}
		}
	}
	if !exited {
		select {
		case waitErr = <-ended:
		case <-time.After(time.Minute):
			_ = syscall.Kill(group, syscall.SIGKILL)
			s.t.Fatalf("the script did not end after the signal:\n%s", readText(s.t, outPath))
		}
	}
	res := keysResult{out: readText(s.t, outPath)}
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		res.code = exit.ExitCode()
	} else if waitErr != nil {
		s.t.Fatal(waitErr)
	}
	s.checkLeaks(res.out)
	return res
}

// ptyPrompt is one prompt of the script, and the answer typed to it.
type ptyPrompt struct {
	shown string // the text the script shows before it reads the answer
	typed string // what is typed, with its line end
}

// runOnPty runs the script on a terminal, as a person runs it: each answer is
// typed once its prompt is shown, and a moment after it, so the typing is never
// taken for type-ahead. The result has what the terminal showed. The caller
// checks it for leaks, since the terminal shows the client_id it is typed.
func (s *keysSandbox) runOnPty(prompts []ptyPrompt) keysResult {
	s.t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "release-keys.sh"))
	if err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", script)
	cmd.Dir = s.repo
	cmd.Env = s.env()
	term, err := pty.Start(cmd)
	if err != nil {
		s.t.Fatal(err)
	}
	defer term.Close()
	var mu sync.Mutex
	var screen bytes.Buffer
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 4096)
		for {
			n, err := term.Read(buf)
			mu.Lock()
			screen.Write(buf[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	shown := func() string {
		mu.Lock()
		defer mu.Unlock()
		return screen.String()
	}
	for _, p := range prompts {
		deadline := time.Now().Add(time.Minute)
		for !strings.Contains(shown(), p.shown) {
			if time.Now().After(deadline) {
				_ = cmd.Process.Kill()
				s.t.Fatalf("the prompt %q was not shown:\n%s", p.shown, shown())
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		if _, err := term.Write([]byte(p.typed)); err != nil {
			s.t.Fatal(err)
		}
	}
	waitErr := cmd.Wait()
	select {
	case <-read:
	case <-time.After(time.Minute):
		s.t.Fatal("the terminal did not close")
	}
	res := keysResult{out: shown()}
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		res.code = exit.ExitCode()
	} else if waitErr != nil {
		s.t.Fatal(waitErr)
	}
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
// bw made, the lines of the secret keys minisign read, and the API key the run
// sends (the oracle).
func (s *keysSandbox) secrets() []string {
	s.t.Helper()
	var out []string
	for _, name := range []string{"passwords", "secret-keys", "api-key"} {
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

// checkLoggedOut is what a run ends with when its login never completed, or when
// its logout worked: the vault is unauthenticated, and the output says neither
// that bw had nobody to log out, nor that a logout failed.
func checkLoggedOut(t *testing.T, s *keysSandbox, res keysResult) {
	t.Helper()
	if status := readText(t, filepath.Join(s.state, "bw", "status.json")); !strings.Contains(status, `"unauthenticated"`) {
		t.Errorf("the vault ends with bw status %s, want unauthenticated", status)
	}
	for _, msg := range []string{"You are not logged in.", "could not log out"} {
		if strings.Contains(res.out, msg) {
			t.Errorf("the output says %q:\n%s", msg, res.out)
		}
	}
}

// Success: both keys are made, kept in the vault and in GitHub, and their
// public halves are in the checkout. The vault is written before GitHub, and
// GitHub gets the requests the procedure makes: the environment with its
// reviewer and branch policy, the tag policy, the ruleset, the four secrets.
func TestReleaseKeys_Success(t *testing.T) {
	s := newKeysSandbox(t)
	res := s.run(keysRun{stdin: "\n\n"}) // the default server, then the login by email: bw asks for the login itself
	checkKeys(t, s, res)
	calls := s.calls()
	for call, n := range map[string]int{
		"bw config server https://vault.bitwarden.com": 1,
		"bw login --raw":               1,
		"bw generate -uln --length 40": 2,
		"bw create item":               2,
		"bw logout":                    1,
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
		lock   bool     // bw lock is called: this run unlocked the vault
		logout bool     // bw logout is called: this run logged in to the vault
	}{
		{
			name:   "unauthenticated: the server is set, then bw logs in",
			status: `{"serverUrl":null,"status":"unauthenticated"}`,
			run:    keysRun{stdin: "https://vault.test/\n\n"},
			want:   []string{"bw config server https://vault.test", "bw login --raw"},
			not:    []string{"bw unlock"},
			logout: true,
		},
		{
			name:   "unauthenticated: the default server is Bitwarden's cloud",
			status: `{"serverUrl":null,"status":"unauthenticated"}`,
			run:    keysRun{stdin: "\n\n"},
			want:   []string{"bw config server https://vault.bitwarden.com", "bw login --raw"},
			out:    "[https://vault.bitwarden.com]",
			logout: true,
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
			// No serverUrl is bw's default region, the US cloud: the EU one is not it.
			name:   "locked, no serverUrl: the EU cloud is refused, the vault is on the US cloud",
			status: `{"serverUrl":null,"status":"locked"}`,
			run:    keysRun{stdin: "https://vault.bitwarden.eu\n"},
			code:   1,
			out:    "logged in to Bitwarden's US cloud, not https://vault.bitwarden.eu",
			not:    []string{"bw unlock", "bw login", "bw config", "bw generate", "bw create", "gh api -X", "gh secret set"},
		},
		{
			name:   "locked, no serverUrl, another server: stops before the keys",
			status: `{"serverUrl":null,"status":"locked"}`,
			run:    keysRun{stdin: "https://vault.test\n"},
			code:   1,
			out:    "logged in to Bitwarden's US cloud, not https://vault.test",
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
			for call, want := range map[string]bool{"bw lock": tc.lock, "bw logout": tc.logout} {
				if n := callCount(calls, call); n > 1 || (n == 1) != want {
					t.Errorf("%d calls of %s, want it called: %v", n, call, want)
				}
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
		{name: "answer yes", remove: []string{"bw"}, brew: true, stdin: "y\n\n\n", wantBrew: []string{"brew install bitwarden-cli"}},
		{name: "Enter is yes", remove: []string{"bw"}, brew: true, stdin: "\n\n\n", wantBrew: []string{"brew install bitwarden-cli"}},
		{name: "minisign alone", remove: []string{"minisign"}, brew: true, stdin: "\n\n\n", wantBrew: []string{"brew install minisign"}},
		{name: "gh alone", remove: []string{"gh"}, brew: true, stdin: "\n\n\n", wantBrew: []string{"brew install gh"}},
		{name: "jq alone", remove: []string{"jq"}, brew: true, stdin: "\n\n\n", wantBrew: []string{"brew install jq"}},
		{name: "minisign and bw: one question, one line", remove: []string{"minisign", "bw"}, brew: true, stdin: "\n\n\n", wantBrew: []string{"brew install minisign bitwarden-cli"}},
		{name: "gh and jq: one line", remove: []string{"gh", "jq"}, brew: true, stdin: "\n\n\n", wantBrew: []string{"brew install gh jq"}},
		{name: "all four", remove: []string{"minisign", "gh", "bw", "jq"}, brew: true, stdin: "\n\n\n", wantBrew: []string{"brew install minisign gh bitwarden-cli jq"}},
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
		logout  bool     // bw logout is called: the run had logged in to the vault
		github  bool     // the run reached GitHub's writes
		deletes int      // vault items taken back (bw delete item)
		kept    int      // vault items left in the vault
		sets    int      // gh secret set calls
		not     []string // prefixes no call may start with
	}{
		{
			name:  "the vault does not take the second key",
			setup: func(s *keysSandbox) { s.failCreate(2) },
			stdin: "\n\n", out: "did not take the hopssh-desktop key", logout: true, deletes: 1,
		},
		{
			name:  "the vault does not take the first key",
			setup: func(s *keysSandbox) { s.failCreate(1) },
			stdin: "\n\n", out: "did not take the hopssh-release key", logout: true,
		},
		{
			name:  "the vault keeps another password",
			setup: func(s *keysSandbox) { s.tamper("password") },
			stdin: "\n\n", out: "did not keep the hopssh-release key as sent", logout: true, deletes: 1,
		},
		{
			name:  "the vault keeps other notes",
			setup: func(s *keysSandbox) { s.tamper("notes") },
			stdin: "\n\n", out: "did not keep the hopssh-release key as sent", logout: true, deletes: 1,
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
			stdin: "\n\n", out: "minisign could not make the hopssh-release key", logout: true,
		},
		{
			name:  "minisign cannot sign with the new key",
			setup: func(s *keysSandbox) { s.minisignFails(`*" -S "*`) },
			stdin: "\n\n", out: "minisign could not sign with the hopssh-release key", logout: true,
		},
		{
			name:  "minisign does not verify its own signature",
			setup: func(s *keysSandbox) { s.minisignFails(`*" -V "*`) },
			stdin: "\n\n", out: "the hopssh-release key does not check its own signature", logout: true,
		},
		{
			name:  "bw makes a short password",
			setup: func(s *keysSandbox) { s.shortPasswords() },
			stdin: "\n\n", out: "bw made a password of 5 characters, not 40", logout: true,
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
			stdin: "http://vault.test\nhttp://vault.test\nhttp://vault.test\n", out: "must be an https:// address",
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
			stdin: "\n\n", out: "did not take owner as its required reviewer",
			logout: true, github: true, deletes: 2,
			not: []string{"gh secret set", "gh api -X POST repos/example/hopssh/rulesets"},
		},
		{
			// The reviewer must be the owner: a login that is some other user's
			// is not the owner's approval, though it is not empty.
			name:  "the environment names another reviewer",
			setup: func(s *keysSandbox) { s.otherReviewer() },
			stdin: "\n\n", out: "did not take owner as its required reviewer",
			logout: true, github: true, deletes: 2,
			not: []string{"gh secret set", "gh api -X POST repos/example/hopssh/rulesets"},
		},
		{
			name:  "minisign writes a public key whose key id is not 16 hex digits",
			setup: func(s *keysSandbox) { s.minisignShortKeyID() },
			stdin: "\n\n", out: "no key id in the public key of hopssh-release", logout: true,
			not: []string{"bw create item", "gh api -X", "gh secret set"},
		},
		{
			name: "GitHub refuses the environment",
			setup: func(s *keysSandbox) {
				s.failGitHub("api -X PUT repos/example/hopssh/environments/release-signing --input -")
			},
			stdin: "\n\n", out: "fake gh: refused", logout: true, github: true, deletes: 2,
		},
		{
			name:  "GitHub refuses the first secret: nothing reached GitHub",
			setup: func(s *keysSandbox) { s.failGitHub("secret set HOPSSH_RELEASE_KEY --env release-signing") },
			stdin: "\n\n", out: "could not set HOPSSH_RELEASE_KEY", logout: true, github: true, deletes: 2, sets: 1,
		},
		{
			name:  "GitHub refuses the third secret: the vault keeps the items",
			setup: func(s *keysSandbox) { s.failGitHub("secret set HOPSSH_DESKTOP_KEY --env release-signing") },
			stdin: "\n\n", out: "from this run: HOPSSH_RELEASE_KEY HOPSSH_RELEASE_KEY_PASSWORD. The vault keeps this run's items. Rerun with --replace",
			logout: true, github: true, kept: 2, sets: 3,
		},
		{
			name:  "bw status gives no answer: refused before anything is made",
			setup: func(s *keysSandbox) { os.Remove(filepath.Join(s.state, "bw", "status.json")) },
			stdin: "\n", out: "bw status did not give its answer",
			not: []string{"bw config", "bw login", "bw unlock", "bw logout", "bw lock", "bw generate", "bw create", "minisign", "gh api -X", "gh secret set"},
		},
		{
			name:  "bw status gives text that is not JSON: refused before anything is made",
			setup: func(s *keysSandbox) { s.vault("not json") },
			stdin: "\n", out: "bw status did not give its answer",
			not: []string{"bw config", "bw login", "bw unlock", "bw logout", "bw lock", "bw generate", "bw create", "minisign", "gh api -X", "gh secret set"},
		},
		{
			name:  "bw cannot make a password: the run stops, and nothing is kept",
			setup: func(s *keysSandbox) { s.bwKnob("generate-fail", "") },
			stdin: "\n\n", out: "bw could not make a password", logout: true,
			// minisign -v (the version check) runs before the keys are made.
			not: []string{"bw create", "minisign -G", "minisign -S", "minisign -V", "gh api -X", "gh secret set"},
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
			for call, want := range map[string]bool{"bw lock": false, "bw logout": tc.logout} {
				if n := callCount(calls, call); n > 1 || (n == 1) != want {
					t.Errorf("%d calls of %s, want it called: %v", n, call, want)
				}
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
			res := s.run(keysRun{stdin: "\n\n", args: []string{"--replace"}})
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
		checkKeys(t, s, s.run(keysRun{stdin: "\n\n"}))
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
		checkKeys(t, s, s.run(keysRun{stdin: "\n\n"}))
		if got := callsStartingWith(s.calls(), "gh secret list"); len(got) != 0 {
			t.Errorf("gh secret list was called for an environment that does not exist: %q", got)
		}
	})
}

// The server is an https:// address with a host name. A stray bracket or a
// space is refused and the prompt is asked again, three refusals at most; bw is
// never asked to configure a bad address. A configured address that is not
// valid is not the default.
func TestReleaseKeys_ServerAddress(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  string   // what bw status prints
		stdin   string   // the answers: the server (Enter is the default), then the login method (Enter is 1)
		prompts int      // how often the server prompt is shown
		code    int      // the exit code
		out     string   // the output has this
		want    []string // calls the script must make, once each
		not     []string // prefixes no call may start with
	}{
		{
			name:    "a stray bracket is refused and asked again; the next answer is used",
			status:  `{"serverUrl":null,"status":"unauthenticated"}`,
			stdin:   "https://vault.test]\nhttps://vault.test\n\n",
			prompts: 2,
			out:     "must be an https:// address",
			want:    []string{"bw config server https://vault.test", "bw login --raw"},
			not:     []string{"bw config server https://vault.test]"},
		},
		{
			name:    "a configured address that is not valid is not the default",
			status:  `{"serverUrl":"https://vault.test]","status":"unauthenticated"}`,
			stdin:   "\n\n",
			prompts: 1,
			out:     "[https://vault.bitwarden.com]",
			want:    []string{"bw config server https://vault.bitwarden.com", "bw login --raw"},
			not:     []string{"bw config server https://vault.test]"},
		},
		{
			name:    "a port and a path are kept, a trailing slash is dropped",
			status:  `{"serverUrl":null,"status":"unauthenticated"}`,
			stdin:   "https://vault.test:8443/bw/\n\n",
			prompts: 1,
			want:    []string{"bw config server https://vault.test:8443/bw"},
		},
		{
			name:    "three refusals stop it before bw is asked to configure a server",
			status:  `{"serverUrl":null,"status":"unauthenticated"}`,
			stdin:   "http://vault.test\nhttps://vault.test]\nhttps://vault test\n",
			prompts: 3,
			code:    1,
			out:     "must be an https:// address",
			not:     []string{"bw config", "bw login", "bw unlock", "bw logout", "bw lock", "bw generate", "bw create", "minisign", "gh api -X", "gh secret set"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			s.vault(tc.status)
			res := s.run(keysRun{stdin: tc.stdin})
			if tc.code == 0 {
				checkKeys(t, s, res)
			} else if res.code != tc.code {
				t.Fatalf("exit %d, want %d\n%s", res.code, tc.code, res.out)
			}
			if n := strings.Count(res.out, "Bitwarden or Vaultwarden server ["); n != tc.prompts {
				t.Errorf("the server prompt is shown %d times, want %d:\n%s", n, tc.prompts, res.out)
			}
			if tc.out != "" && !strings.Contains(res.out, tc.out) {
				t.Errorf("the output does not say %q:\n%s", tc.out, res.out)
			}
			calls := s.calls()
			for _, w := range tc.want {
				if n := callCount(calls, w); n != 1 {
					t.Errorf("%d calls of %q, want 1", n, w)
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

// Logging in with an API key (for a vault whose two-step login is a passkey or a
// security key): the script asks for the client_id and the client_secret, which
// it reads without echo, gives them to bw only through the environment of the
// login call, and logs the vault out at the end, which also takes the client
// secret that bw keeps.
func TestReleaseKeys_APIKey(t *testing.T) {
	const clientID = "user.test-client-id"
	const clientSecret = "test-client-secret-7f3a9c2e41"
	t.Run("the key logs in, the vault is unlocked, and it is logged out at the end", func(t *testing.T) {
		t.Parallel()
		s := newKeysSandbox(t)
		s.apiKey(clientID, clientSecret)
		res := s.run(keysRun{stdin: "\n2\n" + clientID + "\n" + clientSecret + "\n"})
		checkKeys(t, s, res)
		calls := s.calls()
		for call, n := range map[string]int{"bw login --apikey": 1, "bw unlock --raw": 1, "bw logout": 1, "bw lock": 0, "bw login --raw": 0} {
			if got := callCount(calls, call); got != n {
				t.Errorf("%d calls of %q, want %d", got, call, n)
			}
		}
		login, unlock := callIndexes(calls, "bw login --apikey"), callIndexes(calls, "bw unlock --raw")
		if len(login) != 1 || len(unlock) != 1 || login[0] > unlock[0] {
			t.Errorf("the API-key login is at %v and the unlock at %v: want the login first", login, unlock)
		}
		if last := calls[len(calls)-1]; last != "bw logout" {
			t.Errorf("the last call is %q, want bw logout", last)
		}
		if got := strings.TrimSpace(readText(t, filepath.Join(s.state, "bw", "apikey-env"))); got != "apikey id=yes secret=yes" {
			t.Errorf("bw got %q through its environment, want the client_id and the client_secret as given", got)
		}
		if leaks := s.envLeaks(); len(leaks) != 0 {
			t.Errorf("the API key variables were in the environment of %q", leaks)
		}
		// The shell drops the key after the login: no later call of bw may find it there.
		if held := s.shellHoldsKey(); len(held) != 0 {
			t.Errorf("the script's shell still held the API key at a call of bw to unlock: %q", held)
		}
	})
}

// An empty answer to client_id or client_secret is asked again, as a paste that
// ends in a line break followed by Enter gives one; spaces and a carriage return
// around a pasted value are dropped. bw gets the values as given, and nothing is
// asked of it before both are there.
func TestReleaseKeys_APIKeyAskedAgain(t *testing.T) {
	const clientID = "user.test-client-id"
	const clientSecret = "test-client-secret-7f3a9c2e41"
	for _, tc := range []struct {
		name    string
		stdin   string
		idAsks  int // how often client_id: is shown
		secAsks int // how often client_secret is asked for
	}{
		{"an empty client_secret, after a client_id pasted with its line break", "\n2\n" + clientID + "\n\n" + clientSecret + "\n", 1, 2},
		{"an empty client_id", "\n2\n\n" + clientID + "\n" + clientSecret + "\n", 2, 1},
		{"two empty answers to each", "\n2\n\n \n" + clientID + "\n\n\r\n" + clientSecret + "\n", 3, 3},
		{"spaces and a carriage return around the pasted values", "\n2\n  " + clientID + " \r\n\t" + clientSecret + "  \r\n", 1, 1},
		{"a carriage return before the pasted values", "\n2\n\r  " + clientID + "\n\r\t" + clientSecret + "\n", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			s.apiKey(clientID, clientSecret)
			res := s.run(keysRun{stdin: tc.stdin})
			checkKeys(t, s, res)
			if n := strings.Count(res.out, "client_id: "); n != tc.idAsks {
				t.Errorf("client_id was asked %d times, want %d:\n%s", n, tc.idAsks, res.out)
			}
			if n := strings.Count(res.out, "client_secret (not shown): "); n != tc.secAsks {
				t.Errorf("client_secret was asked %d times, want %d:\n%s", n, tc.secAsks, res.out)
			}
			calls := s.calls()
			if n := callCount(calls, "bw login --apikey"); n != 1 {
				t.Errorf("%d calls of bw login --apikey, want 1", n)
			}
			if got := strings.TrimSpace(readText(t, filepath.Join(s.state, "bw", "apikey-env"))); got != "apikey id=yes secret=yes" {
				t.Errorf("bw got %q through its environment, want the client_id and the client_secret as given", got)
			}
		})
	}
}

// An API key the script cannot use stops it before bw is asked for more, and a
// login that did happen is logged out.
func TestReleaseKeys_APIKeyRefused(t *testing.T) {
	const clientID = "user.test-client-id"
	const clientSecret = "test-client-secret-7f3a9c2e41"
	nothingMade := []string{"bw generate", "bw create", "minisign", "gh api -X", "gh secret set"}
	for _, tc := range []struct {
		name   string
		setup  func(*keysSandbox)
		stdin  string
		out    string   // the output has this
		logout bool     // bw logout is called: this run logged in to the vault
		not    []string // prefixes no call may start with
	}{
		{
			name:  "three empty client_ids: refused before bw is asked to log in",
			stdin: "\n2\n\n \n\r\n" + clientSecret + "\n",
			out:   "needs a client_id and a client_secret",
			not:   append([]string{"bw login", "bw unlock", "bw logout"}, nothingMade...),
		},
		{
			name:  "three empty client_secrets: refused before bw is asked to log in",
			stdin: "\n2\n" + clientID + "\n\n \n\r\n",
			out:   "needs a client_id and a client_secret",
			not:   append([]string{"bw login", "bw unlock", "bw logout"}, nothingMade...),
		},
		{
			name:  "the API key is refused: the script's message, nothing made, nothing to log out",
			setup: func(s *keysSandbox) { s.apiKeyFails() },
			stdin: "\n2\n" + clientID + "\n" + clientSecret + "\n",
			out:   "could not log in with the API key",
			not:   append([]string{"bw unlock", "bw login --raw", "bw lock"}, nothingMade...),
		},
		{
			name:   "the unlock fails after the API key login: the script's message, nothing made, logged out",
			setup:  func(s *keysSandbox) { s.unlockFails() },
			stdin:  "\n2\n" + clientID + "\n" + clientSecret + "\n",
			out:    "could not unlock the vault",
			logout: true,
			not:    append([]string{"bw login --raw", "bw lock"}, nothingMade...),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			s.apiKey(clientID, clientSecret)
			if tc.setup != nil {
				tc.setup(s)
			}
			res := s.run(keysRun{stdin: tc.stdin})
			if res.code != 1 {
				t.Fatalf("exit %d, want 1\n%s", res.code, res.out)
			}
			if !strings.Contains(res.out, tc.out) {
				t.Errorf("the output does not say %q:\n%s", tc.out, res.out)
			}
			calls := s.calls()
			if n := callCount(calls, "bw logout"); n > 1 || (n == 1) != tc.logout {
				t.Errorf("%d calls of bw logout, want it called: %v", n, tc.logout)
			}
			checkLoggedOut(t, s, res)
			for _, p := range tc.not {
				if got := callsStartingWith(calls, p); len(got) != 0 {
					t.Errorf("calls %q: none may start with %q", got, p)
				}
			}
		})
	}
}

// What bw says after a login is checked before any key is made. A login that
// gives no session, a vault that is not unlocked, or one on another server stops
// the script; a failed email login points to the API key; and an answer other
// than 1 or 2 to the login question stops it before bw is asked to log in.
func TestReleaseKeys_LoginChecks(t *testing.T) {
	nothingMade := []string{"bw generate", "bw create", "bw unlock", "minisign", "gh api -X", "gh secret set"}
	for _, tc := range []struct {
		name   string
		setup  func(*keysSandbox)
		stdin  string
		out    string // the output has this
		logout bool   // bw logout is called: this run logged in to the vault
	}{
		{
			name:  "the email login fails: the message names the API key option",
			setup: func(s *keysSandbox) { s.loginRaw("no-providers") },
			stdin: "\n\n",
			out:   "choose 2 (personal API key)",
		},
		{
			name:  "the email login is refused: the message names the API key option",
			setup: func(s *keysSandbox) { s.loginRaw("fail") },
			stdin: "\n\n",
			out:   "choose 2 (personal API key)",
		},
		{
			// bw status fails once the login has completed: the script stops there, and
			// the cleanup still tries the logout.
			name:   "bw status fails after the login: the logout is still tried",
			setup:  func(s *keysSandbox) { s.bwKnob("status-fail", "") },
			stdin:  "\n\n",
			out:    "bw status did not give its answer",
			logout: true,
		},
		{
			name:   "the email login gives no session",
			setup:  func(s *keysSandbox) { s.loginRaw("empty") },
			stdin:  "\n\n",
			out:    "gave no session",
			logout: true,
		},
		{
			name:   "the vault is locked after the login",
			setup:  func(s *keysSandbox) { s.afterLogin(`{"serverUrl":"https://vault.test","status":"locked"}`) },
			stdin:  "https://vault.test\n\n",
			out:    "reports the vault as locked, not unlocked",
			logout: true,
		},
		{
			name:   "the vault is on another server after the login",
			setup:  func(s *keysSandbox) { s.afterLogin(`{"serverUrl":"https://other.test","status":"unlocked"}`) },
			stdin:  "https://vault.test\n\n",
			out:    "reports the vault on https://other.test, not https://vault.test",
			logout: true,
		},
		{
			name:   "the vault is on Bitwarden's US cloud after the login",
			setup:  func(s *keysSandbox) { s.afterLogin(`{"serverUrl":null,"status":"unlocked"}`) },
			stdin:  "https://vault.test\n\n",
			out:    "reports the vault on Bitwarden's US cloud, not https://vault.test",
			logout: true,
		},
		{
			name:   "the vault is on the US cloud after a login to the EU cloud",
			setup:  func(s *keysSandbox) { s.afterLogin(`{"serverUrl":null,"status":"unlocked"}`) },
			stdin:  "https://vault.bitwarden.eu\n\n",
			out:    "reports the vault on Bitwarden's US cloud, not https://vault.bitwarden.eu",
			logout: true,
		},
		{
			name:  "the login question is answered with neither 1 nor 2",
			stdin: "\n3\n",
			out:   "choose 1 or 2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			if tc.setup != nil {
				tc.setup(s)
			}
			res := s.run(keysRun{stdin: tc.stdin})
			if res.code != 1 {
				t.Fatalf("exit %d, want 1\n%s", res.code, res.out)
			}
			if !strings.Contains(res.out, tc.out) {
				t.Errorf("the output does not say %q:\n%s", tc.out, res.out)
			}
			calls := s.calls()
			if n := callCount(calls, "bw logout"); n > 1 || (n == 1) != tc.logout {
				t.Errorf("%d calls of bw logout, want it called: %v", n, tc.logout)
			}
			if n := callCount(calls, "bw lock"); n != 0 {
				t.Errorf("%d calls of bw lock, want none", n)
			}
			checkLoggedOut(t, s, res)
			for _, p := range nothingMade {
				if got := callsStartingWith(calls, p); len(got) != 0 {
					t.Errorf("calls %q: none may start with %q", got, p)
				}
			}
		})
	}
}

// Ctrl-C, TERM, the terminal closing (HUP) and Ctrl-\ (QUIT) end the run with a
// message, and the cleanup still runs: the temporary folder goes, and the vault
// is logged out when a login of this run completed. At the login question and at the
// client_secret prompt nothing is made. A signal during a call of bw or minisign
// stops that call, and the run takes back what it made. A signal while GitHub is
// written keeps the vault items when a secret may have reached GitHub. A second
// signal while the cleanup runs does not stop it.
func TestReleaseKeys_Interrupt(t *testing.T) {
	// checkInterrupted is what every interrupted run shows: exit 130, the
	// message, and an empty temporary folder.
	checkInterrupted := func(t *testing.T, s *keysSandbox, res keysResult) {
		t.Helper()
		if res.code != 130 {
			t.Errorf("exit %d, want 130\n%s", res.code, res.out)
		}
		if !strings.Contains(res.out, "release-keys.sh: interrupted") {
			t.Errorf("the output does not say the run was interrupted:\n%s", res.out)
		}
		if left, _ := os.ReadDir(s.tmp); len(left) != 0 {
			t.Errorf("the temporary folder has %d entries after the run", len(left))
		}
	}

	t.Run("at the login question: nothing is made", func(t *testing.T) {
		t.Parallel()
		s := newKeysSandbox(t)
		res := s.runInterrupted("\n", func(output string) bool {
			return strings.Contains(output, "Choose 1 or 2")
		})
		checkInterrupted(t, s, res)
		calls := s.calls()
		for _, p := range []string{"bw login", "bw logout", "bw lock", "bw generate", "bw create", "minisign", "gh api -X", "gh secret set"} {
			if got := callsStartingWith(calls, p); len(got) != 0 {
				t.Errorf("calls %q: none may start with %q", got, p)
			}
		}
		if n := len(s.vaultItems()); n != 0 {
			t.Errorf("%d vault items, want none", n)
		}
	})

	t.Run("at the client_secret prompt: nothing is made", func(t *testing.T) {
		t.Parallel()
		s := newKeysSandbox(t)
		res := s.runInterrupted("\n2\nuser.test-client-id\n", func(output string) bool {
			return strings.Contains(output, "client_secret (not shown):")
		})
		checkInterrupted(t, s, res)
		calls := s.calls()
		for _, p := range []string{"bw login", "bw logout", "bw unlock", "bw lock", "bw generate", "bw create", "minisign", "gh api -X", "gh secret set"} {
			if got := callsStartingWith(calls, p); len(got) != 0 {
				t.Errorf("calls %q: none may start with %q", got, p)
			}
		}
		if n := len(s.vaultItems()); n != 0 {
			t.Errorf("%d vault items, want none", n)
		}
	})

	// A call of bw or minisign that is interrupted: the run stops there, takes
	// back what it made, and logs the vault out or locks it again, as it owes.
	for _, tc := range []struct {
		name    string
		status  string // what bw status prints, when not the default
		stdin   string
		setup   func(*keysSandbox)        // makes the call stop
		blocked func(*keysSandbox) string // the file that shows the call has stopped
		lock    bool                      // bw lock is called: the run unlocked the vault
		logout  bool                      // bw logout is called: the run logged in
		not     []string                  // prefixes no call may start with
	}{
		{
			// The login has not completed when the call stops: there is nothing to log out of.
			name:    "during bw login, before it completes: nothing to log out",
			stdin:   "\n\n",
			setup:   func(s *keysSandbox) { s.bwKnob("block", "login") },
			blocked: bwBlocked,
			not:     []string{"bw unlock", "bw create", "minisign", "gh api -X", "gh secret set"},
		},
		{
			name:  "during the API-key login, before it completes: nothing to log out",
			stdin: "\n2\nuser.test-client-id\ntest-client-secret-7f3a9c2e41\n",
			setup: func(s *keysSandbox) {
				s.apiKey("user.test-client-id", "test-client-secret-7f3a9c2e41")
				s.bwKnob("block", "login")
			},
			blocked: bwBlocked,
			not:     []string{"bw unlock", "bw create", "minisign", "gh api -X", "gh secret set"},
		},
		{
			name:    "during bw unlock: the vault is locked again",
			status:  `{"serverUrl":null,"status":"locked"}`,
			stdin:   "\n",
			setup:   func(s *keysSandbox) { s.bwKnob("block", "unlock") },
			blocked: bwBlocked,
			lock:    true,
			not:     []string{"bw login", "bw logout", "bw create", "minisign", "gh api -X", "gh secret set"},
		},
		{
			name:    "during bw generate: no key is made, and the vault is logged out",
			stdin:   "\n\n",
			setup:   func(s *keysSandbox) { s.bwKnob("block", "generate") },
			blocked: bwBlocked,
			logout:  true,
			// minisign -v (the version check) runs before the keys are made.
			not: []string{"bw create", "minisign -G", "minisign -S", "minisign -V", "gh api -X", "gh secret set"},
		},
		{
			name:    "during minisign -G: no key is kept, and the vault is logged out",
			stdin:   "\n\n",
			setup:   func(s *keysSandbox) { s.blockMinisign("-G") },
			blocked: minisignBlocked,
			logout:  true,
			not:     []string{"minisign -S", "minisign -V", "bw create", "gh api -X", "gh secret set"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			if tc.status != "" {
				s.vault(tc.status)
			}
			tc.setup(s)
			blocked := tc.blocked(s)
			res := s.runSignalled(tc.stdin, syscall.SIGINT, func(string) bool {
				_, err := os.Stat(blocked)
				return err == nil
			}, nil)
			checkInterrupted(t, s, res)
			calls := s.calls()
			for call, want := range map[string]bool{"bw lock": tc.lock, "bw logout": tc.logout} {
				if n := callCount(calls, call); n > 1 || (n == 1) != want {
					t.Errorf("%d calls of %s, want it called: %v", n, call, want)
				}
			}
			for _, p := range tc.not {
				if got := callsStartingWith(calls, p); len(got) != 0 {
					t.Errorf("calls %q: none may start with %q", got, p)
				}
			}
			if !tc.lock {
				checkLoggedOut(t, s, res)
			}
			if n := len(s.vaultItems()) + len(s.trashedItems()); n != 0 {
				t.Errorf("%d vault items, want none", n)
			}
		})
	}

	// Each signal while GitHub's writes are blocked: the items go to the trash,
	// the logout comes after them, and the message says so.
	for _, sig := range []struct {
		name string
		sig  syscall.Signal
	}{
		{"Ctrl-C", syscall.SIGINT},
		{"the terminal closing", syscall.SIGHUP},
		{"Ctrl-\\", syscall.SIGQUIT},
	} {
		t.Run("while GitHub is written, after both vault items are made ("+sig.name+"): the items go to the trash", func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			s.blockEnvironment()
			blocked := filepath.Join(s.github, "blocked")
			res := s.runSignalled("\n\n", sig.sig, func(string) bool {
				_, err := os.Stat(blocked)
				return err == nil
			}, nil)
			checkInterrupted(t, s, res)
			calls := s.calls()
			if n := callCount(calls, "gh api -X PUT repos/example/hopssh/environments/release-signing --input -"); n != 1 {
				t.Errorf("%d environment PUTs, want the one that was interrupted", n)
			}
			if got := callsStartingWith(calls, "gh secret set "); len(got) != 0 {
				t.Errorf("a secret reached GitHub: %q", got)
			}
			deletes, logouts := callIndexes(calls, "bw delete item"), callIndexes(calls, "bw logout")
			if len(deletes) != 2 {
				t.Errorf("%d vault items taken back, want 2", len(deletes))
			}
			if len(logouts) != 1 || (len(deletes) > 0 && logouts[0] < deletes[len(deletes)-1]) {
				t.Errorf("bw logout at %v: want it once, after the deletes at %v", logouts, deletes)
			}
			if n := callCount(calls, "bw lock"); n != 0 {
				t.Errorf("%d calls of bw lock, want none", n)
			}
			if n := len(s.trashedItems()); n != 2 {
				t.Errorf("%d items in the trash of the vault, want 2", n)
			}
			if n := len(s.vaultItems()); n != 0 {
				t.Errorf("%d items left in the vault, want none", n)
			}
			if !strings.Contains(res.out, "went to the trash of the vault") {
				t.Errorf("the output does not say the items went to the trash:\n%s", res.out)
			}
		})
	}

	// A second Ctrl-C while the cleanup logs the vault out does not stop the
	// logout: the vault ends logged out, as the run owed.
	t.Run("a second Ctrl-C while the cleanup logs the vault out: the logout still completes", func(t *testing.T) {
		t.Parallel()
		s := newKeysSandbox(t)
		s.blockEnvironment()
		s.bwKnob("logout-slow", "")
		blocked := filepath.Join(s.github, "blocked")
		started := filepath.Join(s.state, "bw", "logout-started")
		res := s.runSignalled("\n\n", syscall.SIGINT, func(string) bool {
			_, err := os.Stat(blocked)
			return err == nil
		}, func() bool {
			_, err := os.Stat(started)
			return err == nil
		})
		checkInterrupted(t, s, res)
		if status := readText(t, filepath.Join(s.state, "bw", "status.json")); !strings.Contains(status, `"unauthenticated"`) {
			t.Errorf("the vault is not logged out after the run: %s", status)
		}
		if n := callCount(s.calls(), "bw logout"); n != 1 {
			t.Errorf("%d calls of bw logout, want 1", n)
		}
		if n := len(s.trashedItems()); n != 2 {
			t.Errorf("%d items in the trash of the vault, want 2", n)
		}
	})

	// A signal while a secret's call is blocked: GitHub may have the secret, so
	// the vault keeps the items, and the message says which secret that is.
	for _, tc := range []struct {
		name   string
		secret string // the secret whose call stops, once the secret is stored
		sets   int    // gh secret set calls: the one that stopped is the last
		out    string // the output says this
	}{
		{
			name:   "during the call that sets the first secret: the vault keeps the items",
			secret: "HOPSSH_RELEASE_KEY",
			sets:   1,
			out:    "GitHub may have HOPSSH_RELEASE_KEY from this run: its call was interrupted",
		},
		{
			name:   "during the call that sets the first password: the vault keeps the items",
			secret: "HOPSSH_RELEASE_KEY_PASSWORD",
			sets:   2,
			out:    "GitHub has these secrets from this run: HOPSSH_RELEASE_KEY. GitHub may have HOPSSH_RELEASE_KEY_PASSWORD from this run: its call was interrupted",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newKeysSandbox(t)
			s.blockSecret(tc.secret)
			blocked := filepath.Join(s.github, "blocked-secret")
			res := s.runSignalled("\n\n", syscall.SIGINT, func(string) bool {
				_, err := os.Stat(blocked)
				return err == nil
			}, nil)
			checkInterrupted(t, s, res)
			if !strings.Contains(res.out, tc.out) {
				t.Errorf("the output does not say %q:\n%s", tc.out, res.out)
			}
			calls := s.calls()
			if got := callsStartingWith(calls, "gh secret set "); len(got) != tc.sets {
				t.Errorf("%d gh secret set calls, want %d: %q", len(got), tc.sets, got)
			}
			if got := callsStartingWith(calls, "bw delete item"); len(got) != 0 {
				t.Errorf("%d vault items taken back, though GitHub may have a secret of this run: %q", len(got), got)
			}
			if n := len(s.vaultItems()); n != 2 {
				t.Errorf("%d items in the vault, want 2", n)
			}
			if n := len(s.trashedItems()); n != 0 {
				t.Errorf("%d items in the trash, want none", n)
			}
			if n := callCount(calls, "bw logout"); n != 1 {
				t.Errorf("%d calls of bw logout, want 1", n)
			}
		})
	}
}

// A logout that bw refuses is said so. The keys are made all the same, and the
// run keeps its exit status, since the API key that bw still holds is for the
// owner to take away. The message names that API key only when this run used
// one.
func TestReleaseKeys_LogoutFailure(t *testing.T) {
	const clientID = "user.test-client-id"
	const clientSecret = "test-client-secret-7f3a9c2e41"
	const message = "release-keys.sh: could not log out of the vault: run bw logout by hand"
	const apiKeySentence = ". An API key you used stays stored until then"
	t.Run("with the email login: the message does not name an API key", func(t *testing.T) {
		t.Parallel()
		s := newKeysSandbox(t)
		s.bwKnob("logout-fail", "")
		res := s.run(keysRun{stdin: "\n\n"})
		checkKeys(t, s, res)
		if !strings.Contains(res.out, message+"\n") {
			t.Errorf("the output does not say the logout failed:\n%s", res.out)
		}
		if strings.Contains(res.out, apiKeySentence) {
			t.Errorf("the output names an API key this run did not use:\n%s", res.out)
		}
	})
	t.Run("with the API key: the message names it", func(t *testing.T) {
		t.Parallel()
		s := newKeysSandbox(t)
		s.apiKey(clientID, clientSecret)
		s.bwKnob("logout-fail", "")
		res := s.run(keysRun{stdin: "\n2\n" + clientID + "\n" + clientSecret + "\n"})
		checkKeys(t, s, res)
		if !strings.Contains(res.out, message+apiKeySentence+"\n") {
			t.Errorf("the output does not say the logout failed and that the API key stays stored:\n%s", res.out)
		}
	})
}

// The client_secret is typed without echo on a terminal: it does not show on the
// screen, and the run goes on with it. The pipes of the other tests cannot show
// an echo, so this one runs the script on a terminal.
func TestReleaseKeys_SecretNotEchoed(t *testing.T) {
	const clientID = "user.test-client-id"
	const clientSecret = "test-client-secret-7f3a9c2e41"
	s := newKeysSandbox(t)
	s.apiKey(clientID, clientSecret)
	res := s.runOnPty([]ptyPrompt{
		{"Bitwarden or Vaultwarden server [", "\n"},
		{"Choose 1 or 2", "2\n"},
		{"client_id:", clientID + "\n"},
		{"client_secret (not shown):", clientSecret + "\n"},
	})
	if strings.Contains(res.out, clientSecret) {
		t.Errorf("the terminal showed the client_secret:\n%s", res.out)
	}
	// The client_id is typed and shown: it is not a secret, so the leak check
	// looks at what the terminal showed without it.
	s.checkLeaks(strings.ReplaceAll(res.out, clientID, ""))
	checkKeys(t, s, res)
}
