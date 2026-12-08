#!/usr/bin/env bash
# release-keys.sh [--replace]
#
# Makes the two signing keys of hopssh releases (docs/wiki/decisions/
# update-signing.md) and keeps them. Run it once, yourself, from the root of a
# checkout, on your own machine. It asks you for nothing secret: the passwords
# are generated, and bw asks for your vault login itself.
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
# --replace finishes the job.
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
logged_in=0       # 1 once this run has logged in to the vault or unlocked it
done_secrets=""   # the GitHub secrets this run has set

say() { printf '\n==> %s\n' "$*"; }
die() { printf 'release-keys.sh: %s\n' "$*" >&2; exit 1; }

# cleanup runs when the script ends, for whatever reason. A failed run takes
# back the vault items it made, unless a secret has reached GitHub: then the
# vault keeps them, with the keys GitHub has. The vault is locked only if this
# run logged in or unlocked it. The temporary folder goes.
cleanup() {
  local status=$? id deleted=0
  if [ "$status" -ne 0 ] && [ -z "$done_secrets" ] && [ -n "$created_items" ]; then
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
  if [ "$status" -ne 0 ] && [ -n "$done_secrets" ]; then
    echo "release-keys.sh: GitHub has these secrets from this run:$done_secrets. The vault keeps this run's items. Rerun with --replace to make new keys and set all four" >&2
  fi
  if [ "$logged_in" = 1 ]; then bw lock >/dev/null 2>&1 || true; fi
  if [ -n "$tmp" ]; then rm -rf "$tmp"; fi
}
trap cleanup EXIT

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

say "Connecting to your vault"
vault_json=$(bw status)
vault_state=$(printf '%s' "$vault_json" | jq -r .status)
# serverUrl is null when the vault was logged in without bw config server: that
# is Bitwarden's cloud, not an unknown server.
configured=$(printf '%s' "$vault_json" | jq -r '.serverUrl // empty')
configured=${configured%/}
printf 'Bitwarden or Vaultwarden server [%s]: ' "${configured:-$default_server}"
server=""
read -r server || true
server=${server:-${configured:-$default_server}}
server=${server%/}
case $server in
https://?*) ;;
*) die "the server must be an https:// address, not $server" ;;
esac

case $vault_state in
unauthenticated)
  bw config server "$server" >/dev/null
  BW_SESSION=$(bw login --raw)
  logged_in=1
  ;;
locked | unlocked)
  if [ -n "$configured" ]; then
    [ "$configured" = "$server" ] ||
      die "the vault is logged in to $configured, not $server. Run 'bw logout' first, or choose that server"
  else
    case $server in
    https://vault.bitwarden.com | https://vault.bitwarden.eu) ;;
    *) die "the vault is logged in to Bitwarden's cloud, not $server. Run 'bw logout' first, or choose that server" ;;
    esac
  fi
  if [ "$vault_state" = locked ] || [ -z "${BW_SESSION:-}" ]; then
    BW_SESSION=$(bw unlock --raw)
    logged_in=1
  fi
  ;;
*) die "the vault is $vault_state: run bw login or bw unlock yourself, then this again" ;;
esac
export BW_SESSION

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
  pw=$(bw generate -uln --length 40)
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

# The secrets: each one is recorded as set before the next is sent, so a
# failure says which ones GitHub has. The passwords go in by pipe, never as
# arguments.
say "Setting the secrets of $env"
gh secret set HOPSSH_RELEASE_KEY --env "$env" <"$tmp/hopssh-release.key" || die "could not set HOPSSH_RELEASE_KEY"
done_secrets="$done_secrets HOPSSH_RELEASE_KEY"
printf '%s' "$release_pw" | gh secret set HOPSSH_RELEASE_KEY_PASSWORD --env "$env" || die "could not set HOPSSH_RELEASE_KEY_PASSWORD"
done_secrets="$done_secrets HOPSSH_RELEASE_KEY_PASSWORD"
gh secret set HOPSSH_DESKTOP_KEY --env "$env" <"$tmp/hopssh-desktop.key" || die "could not set HOPSSH_DESKTOP_KEY"
done_secrets="$done_secrets HOPSSH_DESKTOP_KEY"
printf '%s' "$desktop_pw" | gh secret set HOPSSH_DESKTOP_KEY_PASSWORD --env "$env" || die "could not set HOPSSH_DESKTOP_KEY_PASSWORD"
done_secrets="$done_secrets HOPSSH_DESKTOP_KEY_PASSWORD"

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
