#!/usr/bin/env bash
# release-keys.sh [--replace]
#
# Makes the two signing keys of hopssh releases (docs/wiki/decisions/
# update-signing.md) and keeps them. Run it once, yourself, from the root of a
# checkout, on your own machine. The passwords are generated, and bw asks for
# your vault login itself. The one secret the script asks for is the client_secret
# of a personal API key: choose that login when your two-step login is a passkey
# or a security key, which bw cannot use. The script reads the secret without
# echo and gives it only to bw. In the web vault the key is under Account
# settings > Security > Keys > View API key.
#
#   - the release key signs SHA256SUMS (hop-agent update, hop-server update);
#   - the desktop key signs the desktop app's updates.
#
# Each is a minisign Ed25519 key with a generated 40-character password. Its
# secret half is kept in two places: your Bitwarden-compatible vault (Bitwarden,
# or a self-hosted Vaultwarden), as an item "hopssh <name> signing key <ID>"
# that holds the password and the key file; and the secrets of the GitHub
# environment release-signing. Nothing is left on disk: the key files are made
# in a temporary folder, which is removed when the script ends. The public
# halves go into the repository:
#
#   internal/selfupdate/keys/hopssh-release.pub
#   clients/desktop/src-tauri/updater.pub
#
# It also sets who may use the keys: the environment release-signing serves
# only tags v*, and only after you approve it (make release approves it from
# your machine, for the release it makes); and a ruleset lets only
# admins of the repository create, move or delete a tag v*. Without these,
# whoever can push a commit and a tag (a stolen token with contents: write)
# would get their code signed.
#
# Keys are not replaced by accident. If the secrets of the environment already
# hold a key, or a public half is already in the checkout, the script stops
# before it changes anything. --replace makes new keys in their place, and only
# while no release is signed with the current keys: a release that has a
# SHA256SUMS.minisig, or a desktop update with a .sig, was checked with them, so
# the devices that trust them would refuse it. The procedure is in
# docs/wiki/decisions/update-signing.md.
#
# Order: first the checks that change nothing (the checkout, the tools, gh, the
# admin rights, the secrets, and with --replace the releases); then the vault,
# where both keys are made, kept and read back; then GitHub is written (the
# environment, its tag policy and reviewer, the ruleset, the four secrets);
# last the two public halves are copied. A run that fails before a secret has
# reached GitHub takes back the vault items it made (they go to the trash of
# the vault). A run that fails after one keeps them, and rerunning with
# --replace finishes the job. Ctrl-C, the terminal closing and Ctrl-\ end a run
# the same way, and so does one cut short in the call that sets a secret: GitHub
# may have that secret. A run that logged in to the vault logs out at the end,
# which also takes the API key that bw keeps; one that only unlocked the vault
# locks it again.
#
# Needs minisign, gh, bw (bitwarden-cli) and jq. Missing ones can be installed
# with Homebrew. gh must be logged in as an admin of the repository. Nothing
# secret is printed.
set -euo pipefail

replace=0
if [ $# -eq 1 ] && [ "$1" = --replace ]; then
  replace=1
elif [ $# -ne 0 ]; then
  echo "usage: release-keys.sh [--replace]   (run it from the root of a hopssh checkout)" >&2
  exit 1
fi

env=release-signing
release_pub=internal/selfupdate/keys/hopssh-release.pub
desktop_pub=clients/desktop/src-tauri/updater.pub
default_server=https://vault.bitwarden.com
tmp=""
key_id=""
key_pw=""
item_id=""
created_items=""  # the ids of the vault items this run made
held=""           # the signing keys the secrets of $env hold already
logged_in=0       # 1 once this run has started a login: cleanup logs the vault out if it completed
api_key_used=0    # 1 once this run has logged in with the API key: a failed logout names it
unlocked=0        # 1 once this run has unlocked a locked vault: cleanup locks it again
done_secrets=""   # the GitHub secrets this run has set
pending=""        # the GitHub secret whose call is running: cut short, it may be at GitHub

say() { printf '\n==> %s\n' "$*"; }
die() { printf 'release-keys.sh: %s\n' "$*" >&2; exit 1; }

# cleanup runs when the script ends, for whatever reason. A failed run takes
# back the vault items it made, unless a secret has reached GitHub, or its call
# was cut short (it may have): then the vault keeps them, with the keys GitHub
# has. A login this run completed is logged out, which takes the API key bw keeps;
# a login that failed or was cut short has nothing to log out of. An unlock is
# locked again. The temporary folder goes. From here on signals are ignored, so a
# second Ctrl-C cannot stop the logout; the commands it runs ignore them too.
cleanup() {
  local status=$? id deleted=0 what="" vault_now="" msg=""
  trap '' INT TERM HUP QUIT
  if [ "$status" -ne 0 ] && [ -z "$done_secrets$pending" ] && [ -n "$created_items" ]; then
    for id in $created_items; do
      if bw delete item "$id" >/dev/null 2>&1; then
        deleted=$((deleted + 1))
      else
        echo "release-keys.sh: could not delete the vault item $id: delete it by hand" >&2
      fi
    done
    if [ "$deleted" -gt 0 ]; then
      echo "release-keys.sh: no secret reached GitHub, so the $deleted vault item(s) this run made went to the trash of the vault" >&2
    fi
  fi
  if [ "$status" -ne 0 ] && [ -n "$done_secrets$pending" ]; then
    if [ -n "$done_secrets" ]; then what="GitHub has these secrets from this run:$done_secrets"; fi
    if [ -n "$pending" ]; then
      if [ -n "$what" ]; then what="$what. "; fi
      what="${what}GitHub may have $pending from this run: its call was interrupted"
    fi
    echo "release-keys.sh: $what. The vault keeps this run's items. Rerun with --replace to make new keys and set all four" >&2
  fi
  if [ "$logged_in" = 1 ]; then
    # bw logout fails with "You are not logged in." when nobody is logged in, and a
    # login that failed or was cut short before it completed leaves nobody. So the
    # logout is not tried when bw says the vault is unauthenticated; when bw gives
    # no answer, it is.
    vault_now=$(bw status 2>/dev/null | jq -r .status 2>/dev/null) || vault_now=""
    if [ "$vault_now" != unauthenticated ] && ! bw logout >/dev/null 2>&1; then
      msg="could not log out of the vault: run bw logout by hand"
      if [ "$api_key_used" = 1 ]; then msg="$msg. An API key you used stays stored until then"; fi
      echo "release-keys.sh: $msg" >&2
    fi
  fi
  if [ "$unlocked" = 1 ]; then bw lock >/dev/null 2>&1 || true; fi
  if [ -n "$tmp" ]; then rm -rf "$tmp"; fi
}
trap cleanup EXIT

# Ctrl-C, TERM, the terminal closing (HUP) and Ctrl-\ (QUIT) end the run the same
# way: its exit runs cleanup. QUIT matters most: without the trap bash ends at
# once, and the key files in the temporary folder stay on disk.
interrupted() { echo "release-keys.sh: interrupted" >&2; exit 130; }
trap interrupted INT TERM HUP QUIT

[ -d internal/selfupdate/keys ] && [ -d clients/desktop/src-tauri ] ||
  die "run it from the root of a hopssh checkout"
if [ "$replace" -eq 0 ]; then
  for f in "$release_pub" "$desktop_pub"; do
    [ ! -e "$f" ] ||
      die "$f is already there. Run this with --replace only to replace the keys: docs/wiki/decisions/update-signing.md"
  done
fi

# The tools this script runs; the names of those not installed.
missing_tools() {
  local missing="" t
  for t in minisign gh bw jq; do
    command -v "$t" >/dev/null 2>&1 || missing="$missing $t"
  done
  printf '%s' "$missing"
}

missing=$(missing_tools)
if [ -n "$missing" ]; then
  formulae=""
  for t in $missing; do
    if [ "$t" = bw ]; then formulae="$formulae bitwarden-cli"; else formulae="$formulae $t"; fi
  done
  command -v brew >/dev/null 2>&1 ||
    die "not installed:$missing. Install the Homebrew formulae$formulae, then run it again"
  printf 'Not installed:%s\nInstall them with Homebrew? [Y/n] ' "$missing"
  answer=y
  read -r answer || answer=n
  case $answer in
  "" | y | Y | yes | Yes | YES)
    # shellcheck disable=SC2086 # the formulae are separate words
    brew install $formulae ;;
  *) die "not installed:$missing. Install them first: brew install$formulae" ;;
  esac
  missing=$(missing_tools)
  [ -z "$missing" ] || die "still not installed:$missing"
fi

gh auth status >/dev/null 2>&1 || die "gh is not logged in (gh auth login)"
repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
[ "$(gh api "repos/$repo" --jq .permissions.admin)" = true ] || die "you are not an admin of $repo"
me=$(gh api user --jq .login)
me_id=$(gh api user --jq .id)

# What GitHub holds already. Reads only, so a refusal here changes nothing. The
# environments are listed first: gh secret list fails for an environment that
# does not exist yet, which is the first run.
environments=$(gh api --paginate "repos/$repo/environments" --jq '.environments[].name')
secret_names=""
if grep -Fxq "$env" <<<"$environments"; then
  secret_names=$(gh secret list --env "$env" --json name --jq '.[].name')
fi
for k in HOPSSH_RELEASE_KEY HOPSSH_DESKTOP_KEY; do
  if grep -Fxq "$k" <<<"$secret_names"; then held="$held $k"; fi
done
if [ -n "$held" ] && [ "$replace" -eq 0 ]; then
  die "the secrets of $env already hold a key:$held. Replacing one is another procedure (docs/wiki/decisions/update-signing.md); run this with --replace only to replace them"
fi
if [ "$replace" -eq 1 ]; then
  # shellcheck disable=SC2016 # $r is a jq variable, not a shell one
signed=$(gh api --paginate "repos/$repo/releases" --jq '.[] as $r | $r.assets[] | select(.name == "SHA256SUMS.minisig" or (.name | endswith(".sig"))) | "\($r.tag_name) \(.name)"')
  if [ -n "$signed" ]; then
    first=$(printf '%s\n' "$signed" | sed -n 1p)
    die "the keys have signed a release ($first), so they are not replaced: docs/wiki/decisions/update-signing.md"
  fi
fi

# valid_server ADDRESS is true for https://host[:port][/path], the host being
# letters, digits, dots and hyphens: no brackets, spaces or other junk.
valid_server() {
  local re='^https://[A-Za-z0-9][A-Za-z0-9.-]*(:[0-9]+)?(/[A-Za-z0-9._~-]+)*$'
  [[ $1 =~ $re ]]
}

# strip_slashes ADDRESS prints ADDRESS without its trailing slashes.
strip_slashes() {
  local s=$1
  while [ "${s%/}" != "$s" ]; do s=${s%/}; done
  printf '%s' "$s"
}

status_failed="bw status did not give its answer: nothing was made"

# ask_api_key NAME PROMPT [-s] asks for one value of the API key and puts it in
# the variable NAME, without the spaces, tabs and carriage return a paste may
# bring. An empty answer is asked again, up to three times: a paste that ends in
# a line break, followed by Enter, gives one. With -s nothing typed is shown.
ask_api_key() {
  local name=$1 prompt=$2 silent=${3-} value tries=0
  while [ "$tries" -lt 3 ]; do
    printf '%s' "$prompt"
    value=""
    if [ "$silent" = -s ]; then
      read -rs value || true
      echo
    else
      read -r value || true
    fi
    # read drops spaces and tabs at the ends only up to a carriage return, so the
    # ends are trimmed again, carriage returns included ([:space:] has them).
    value="${value#"${value%%[![:space:]]*}"}"
    value="${value%"${value##*[![:space:]]}"}"
    if [ -n "$value" ]; then
      printf -v "$name" '%s' "$value"
      return 0
    fi
    tries=$((tries + 1))
    if [ "$tries" -lt 3 ]; then echo "empty: try again" >&2; fi
  done
}

say "Connecting to your vault"
vault_json=$(bw status) || die "$status_failed"
vault_state=$(printf '%s' "$vault_json" | jq -r .status) || die "$status_failed"
# serverUrl is null when the vault was logged in without bw config server: that
# is bw's default region, the US cloud. A configured address that is not valid
# is not offered as the default.
configured=$(printf '%s' "$vault_json" | jq -r '.serverUrl // empty') || die "$status_failed"
configured=$(strip_slashes "$configured")
shown=$default_server
if [ -n "$configured" ] && valid_server "$configured"; then shown=$configured; fi
server=""
tries=0
while [ -z "$server" ]; do
  printf 'Bitwarden or Vaultwarden server [%s]: ' "$shown"
  answer=""
  read -r answer || true
  answer=$(strip_slashes "${answer:-$shown}")
  if valid_server "$answer"; then
    server=$answer
  else
    tries=$((tries + 1))
    [ "$tries" -lt 3 ] || die "the server must be an https:// address with a host name, such as https://vault.example.com"
    echo "the server must be an https:// address with a host name, such as https://vault.example.com: try again" >&2
  fi
done

case $vault_state in
unauthenticated)
  bw config server "$server" >/dev/null || die "bw could not use $server as the server"
  echo
  echo "How do you log in to the vault?"
  echo "  [1] email, master password and two-step code"
  echo "  [2] personal API key (when your two-step login is a passkey or a security key;"
  echo "      web vault: Account settings > Security > Keys > View API key)"
  printf 'Choose 1 or 2 [1]: '
  method=""
  read -r method || true
  case ${method:-1} in
  1)
    logged_in=1
    if ! BW_SESSION=$(bw login --raw); then
      die "could not log in with your email and master password. If bw said \"No providers available for this client.\", your two-step login is a passkey or a security key: run this again and choose 2 (personal API key)"
    fi
    ;;
  2)
    client_id=""
    client_secret=""
    ask_api_key client_id 'client_id: '
    ask_api_key client_secret 'client_secret (not shown): ' -s
    [ -n "$client_id" ] && [ -n "$client_secret" ] || die "the API key needs a client_id and a client_secret"
    logged_in=1
    api_key_used=1
    # bw reads these two from its environment, for this one call only.
    if ! BW_CLIENTID=$client_id BW_CLIENTSECRET=$client_secret bw login --apikey >/dev/null; then
      die "could not log in with the API key: check the client_id and the client_secret, then run this again"
    fi
    unset client_id client_secret
    BW_SESSION=$(bw unlock --raw) || die "could not unlock the vault with your master password"
    ;;
  *) die "choose 1 or 2" ;;
  esac
  ;;
locked | unlocked)
  if [ -n "$configured" ]; then
    [ "$configured" = "$server" ] ||
      die "the vault is logged in to $configured, not $server. Run 'bw logout' first, or choose that server"
  else
    # No serverUrl is the US cloud, bw's default region: never the EU one.
    [ "$server" = https://vault.bitwarden.com ] ||
      die "the vault is logged in to Bitwarden's US cloud, not $server. Run 'bw logout' first, or choose https://vault.bitwarden.com"
  fi
  if [ "$vault_state" = locked ] || [ -z "${BW_SESSION:-}" ]; then
    unlocked=1
    BW_SESSION=$(bw unlock --raw) || die "could not unlock the vault with your master password"
  fi
  ;;
*) die "the vault is $vault_state: run bw login or bw unlock yourself, then this again" ;;
esac
export BW_SESSION

# Before any key is made: bw must have given a session, and the vault must be
# unlocked on the server chosen. Its serverUrl is null for Bitwarden's cloud.
[ -n "${BW_SESSION:-}" ] || die "bw gave no session: nothing was made"
after=$(bw status) || die "$status_failed"
after_state=$(printf '%s' "$after" | jq -r .status) || die "$status_failed"
after_url=$(printf '%s' "$after" | jq -r '.serverUrl // empty') || die "$status_failed"
after_url=$(strip_slashes "$after_url")
[ "$after_state" = unlocked ] || die "bw reports the vault as $after_state, not unlocked: nothing was made"
if [ -n "$after_url" ]; then
  [ "$after_url" = "$server" ] || die "bw reports the vault on $after_url, not $server: nothing was made"
else
  [ "$server" = https://vault.bitwarden.com ] ||
    die "bw reports the vault on Bitwarden's US cloud, not $server: nothing was made"
fi

# minisign 2 makes post-quantum keys unless told -E; Tauri's updater and
# Ubuntu's minisign (which signs in CI) know only Ed25519.
ed25519=()
case "$(minisign -v 2>&1)" in
  *" 0."*) ;;
  *) ed25519=(-E) ;;
esac

# save_item NAME PW PUBKEY WHERE adds the key to the vault as an item and sets
# item_id. The password goes to jq through its environment, the key file to
# jq with --rawfile: neither is an argument.
save_item() {
  local name=$1 pw=$2 pubkey=$3 where=$4
  if ! item_id=$(bw get template item |
    HOPSSH_KEY_PASSWORD="$pw" jq --arg name "hopssh $name signing key $key_id" --arg user "$name" \
      --arg pub "$pubkey" --arg keyid "$key_id" --arg where "$where" --rawfile key "$tmp/$name.key" '
      .type = 1 | .name = $name | .notes = $key | .login.username = $user
      | .login.password = $ENV.HOPSSH_KEY_PASSWORD
      | .fields = [{name: "public key", value: $pub, type: 0},
                   {name: "key id", value: $keyid, type: 0},
                   {name: "GitHub", value: $where, type: 0}]' |
    bw encode | bw create item | jq -r .id); then
    die "the vault did not take the $name key; no secret was set on GitHub"
  fi
  [ -n "$item_id" ] || die "the vault did not take the $name key; no secret was set on GitHub"
  created_items="$created_items $item_id"
}

# check_item NAME PW reads the item back and compares its password and notes
# with what was sent. Only true or false is printed.
check_item() {
  local name=$1 pw=$2 ok
  if ! ok=$(bw get item "$item_id" | HOPSSH_KEY_PASSWORD="$pw" jq -r --rawfile key "$tmp/$name.key" '
    def unnl: if endswith("\n") then .[:-1] else . end;
    (.login.password == $ENV.HOPSSH_KEY_PASSWORD) and ((.notes // "" | unnl) == ($key | unnl))'); then
    die "could not read the $name key back from the vault"
  fi
  [ "$ok" = true ] || die "the vault did not keep the $name key as sent; no secret was set on GitHub"
}

# make_key NAME SECRET makes the key NAME in $tmp, checks that its password
# signs with it, and keeps it in the vault. Sets key_id and key_pw. The
# password reaches minisign and bw through pipes and environments only; what
# minisign prints (its password prompts included) is not shown.
make_key() {
  local name=$1 secret=$2 pw pubkey where
  pw=$(bw generate -uln --length 40) || die "bw could not make a password"
  [ "${#pw}" -eq 40 ] || die "bw made a password of ${#pw} characters, not 40"

  say "Making the $name key"
  printf '%s\n%s\n' "$pw" "$pw" | minisign -G ${ed25519[@]+"${ed25519[@]}"} -p "$tmp/$name.pub" -s "$tmp/$name.key" >/dev/null 2>&1 ||
    die "minisign could not make the $name key"

  printf 'probe\n' >"$tmp/$name.probe"
  printf '%s\n' "$pw" | minisign -S -s "$tmp/$name.key" -m "$tmp/$name.probe" -x "$tmp/$name.probe.minisig" >/dev/null 2>&1 ||
    die "minisign could not sign with the $name key"
  minisign -V -p "$tmp/$name.pub" -m "$tmp/$name.probe" -x "$tmp/$name.probe.minisig" >/dev/null 2>&1 ||
    die "the $name key does not check its own signature"

  key_id=$(sed -n 's/^untrusted comment: minisign public key //p' "$tmp/$name.pub")
  [[ $key_id =~ ^[0-9A-F]{16}$ ]] || die "no key id in the public key of $name"
  pubkey=$(sed -n 2p "$tmp/$name.pub")

  where="environment $env: $secret and ${secret}_PASSWORD"
  save_item "$name" "$pw" "$pubkey" "$where"
  check_item "$name" "$pw"
  key_pw=$pw
}

# A folder under TMPDIR (macOS's mktemp ignores TMPDIR without a template).
# mktemp makes it readable by you alone.
tmp=$(mktemp -d "${TMPDIR:-/tmp}/release-keys.XXXXXXXX")
make_key hopssh-release HOPSSH_RELEASE_KEY
release_id=$key_id
release_pw=$key_pw
make_key hopssh-desktop HOPSSH_DESKTOP_KEY
desktop_id=$key_id
desktop_pw=$key_pw

# From here GitHub is written. The environment, its policy and its ruleset are
# only made when missing, so a rerun is safe; a failure before the first secret
# takes back the vault items (cleanup).
say "Creating the environment $env: only tags v*, and only after $me approves"
gh api -X PUT "repos/$repo/environments/$env" --input - >/dev/null <<EOF
{
  "prevent_self_review": false,
  "reviewers": [{"type": "User", "id": $me_id}],
  "deployment_branch_policy": {"protected_branches": false, "custom_branch_policies": true}
}
EOF
policies=$(gh api "repos/$repo/environments/$env/deployment-branch-policies" --jq '.branch_policies[] | "\(.type) \(.name)"')
if ! grep -Fxq 'tag v*' <<<"$policies"; then
  gh api -X POST "repos/$repo/environments/$env/deployment-branch-policies" -f name='v*' -f type=tag >/dev/null
fi
reviewer=$(gh api "repos/$repo/environments/$env" --jq '[.protection_rules[] | select(.type == "required_reviewers") | .reviewers[].reviewer.login] | join(",")')
[ "$reviewer" = "$me" ] ||
  die "the environment $env did not take $me as its required reviewer; set it by hand (Settings, Environments) before a release"

ruleset="hopssh release tags"
say "Letting only admins create, move or delete tags v* (ruleset \"$ruleset\")"
rulesets=$(gh api "repos/$repo/rulesets" --jq ".[] | select(.name == \"$ruleset\") | .id")
if [ -z "$rulesets" ]; then
  # actor_id 5 is the repository role Admin.
  gh api -X POST "repos/$repo/rulesets" --input - >/dev/null <<EOF
{
  "name": "$ruleset",
  "target": "tag",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["refs/tags/v*"], "exclude": []}},
  "rules": [{"type": "creation"}, {"type": "update"}, {"type": "deletion"}],
  "bypass_actors": [{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}]
}
EOF
fi

# set_secret NAME sets the secret NAME of the environment from its stdin. Each
# one is recorded as set before the next is sent, so a failure says which ones
# GitHub has. While its call runs, NAME is pending: a call that is cut short may
# have left the secret at GitHub, so cleanup keeps the vault items. A call that
# GitHub refuses is not pending. The values go in through the stdin, never as
# arguments.
set_secret() {
  pending=$1
  gh secret set "$1" --env "$env" || { pending=""; die "could not set $1"; }
  pending=""
  done_secrets="$done_secrets $1"
}

say "Setting the secrets of $env"
set_secret HOPSSH_RELEASE_KEY <"$tmp/hopssh-release.key"
set_secret HOPSSH_RELEASE_KEY_PASSWORD < <(printf '%s' "$release_pw")
set_secret HOPSSH_DESKTOP_KEY <"$tmp/hopssh-desktop.key"
set_secret HOPSSH_DESKTOP_KEY_PASSWORD < <(printf '%s' "$desktop_pw")

say "Putting the public halves into the repository"
cp "$tmp/hopssh-release.pub" "$release_pub"
cp "$tmp/hopssh-desktop.pub" "$desktop_pub"
cat "$release_pub" "$desktop_pub"

say "Done. Next:"
cat <<EOF
  1. Commit $release_pub and $desktop_pub. They are public; the script does not commit them.
  2. The secret halves are in your vault, as the items "hopssh hopssh-release signing key $release_id"
     and "hopssh hopssh-desktop signing key $desktop_id" (passwords generated), and in the secrets
     of $env. Nothing secret is left on disk.
  3. From now on the signing of a release waits for an approval of $env.
     make release gives it from this machine, for the release it makes.
EOF
if [ -n "$held" ]; then
  echo "  4. The keys this replaced are no longer used: delete any copy of them (a vault item, a folder)."
fi
