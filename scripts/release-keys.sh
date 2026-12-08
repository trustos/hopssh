#!/usr/bin/env bash
# release-keys.sh [DIR]
#
# Makes the two signing keys of hopssh releases (docs/wiki/decisions/
# update-signing.md) and hands them to GitHub. Run it once, yourself, from
# the root of a checkout, on your own machine:
#
#   - the release key signs SHA256SUMS (hop-agent update, hop-server update);
#   - the desktop key signs the desktop app's updates.
#
# Each is a minisign Ed25519 key with a password you choose. The secret
# halves go to DIR (default ~/hopssh-release-keys) and into the secrets of
# the GitHub environment release-signing; keep DIR offline (a password
# manager, an encrypted drive) and off this machine afterwards. The public
# halves go into the repository:
#
#   internal/selfupdate/keys/hopssh-release.pub
#   clients/desktop/src-tauri/updater.pub
#
# It also sets who may use the keys: the environment release-signing serves
# only tags v*, and only after you approve it (a release waits in GitHub
# Actions until you click "Review deployments"); and a ruleset lets only
# admins of the repository create, move or delete a tag v*. Without these,
# whoever can push a commit and a tag (a stolen token with contents: write)
# would get their code signed.
#
# Needs minisign (brew install minisign) and gh, logged in as an admin of the
# repository. Nothing secret is printed.
set -euo pipefail

dir=${1:-$HOME/hopssh-release-keys}
env=release-signing
release_pub=internal/selfupdate/keys/hopssh-release.pub
desktop_pub=clients/desktop/src-tauri/updater.pub

say() { printf '\n==> %s\n' "$*"; }
die() { printf 'release-keys.sh: %s\n' "$*" >&2; exit 1; }

[ -d internal/selfupdate/keys ] || die "run it from the root of a hopssh checkout"
command -v minisign >/dev/null || die "minisign is not installed (brew install minisign)"
command -v gh >/dev/null || die "gh is not installed (brew install gh)"
gh auth status >/dev/null 2>&1 || die "gh is not logged in (gh auth login)"
for f in "$release_pub" "$desktop_pub"; do
  [ -e "$f" ] && die "$f is already there. Replacing a key is another procedure: docs/wiki/decisions/update-signing.md"
done
[ -e "$dir" ] && die "$dir is already there; name another folder: release-keys.sh DIR"

# minisign 2 makes post-quantum keys unless told -E; Tauri's updater and
# Ubuntu's minisign (which signs in CI) know only Ed25519.
ed25519=()
case "$(minisign -v 2>&1)" in
  *" 0."*) ;;
  *) ed25519=(-E) ;;
esac

repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
[ "$(gh api "repos/$repo" --jq .permissions.admin)" = true ] || die "you are not an admin of $repo"
me=$(gh api user --jq .login)
me_id=$(gh api user --jq .id)

say "Creating the environment $env: only tags v*, and only after $me approves"
gh api -X PUT "repos/$repo/environments/$env" --input - >/dev/null <<EOF
{
  "prevent_self_review": false,
  "reviewers": [{"type": "User", "id": $me_id}],
  "deployment_branch_policy": {"protected_branches": false, "custom_branch_policies": true}
}
EOF
if ! gh api "repos/$repo/environments/$env/deployment-branch-policies" --jq '.branch_policies[] | "\(.type) \(.name)"' | grep -Fxq 'tag v*'; then
  gh api -X POST "repos/$repo/environments/$env/deployment-branch-policies" -f name='v*' -f type=tag >/dev/null
fi
[ "$(gh api "repos/$repo/environments/$env" --jq '[.protection_rules[] | select(.type == "required_reviewers") | .reviewers[].reviewer.login] | join(",")')" = "$me" ] ||
  die "the environment $env did not take $me as its required reviewer; set it by hand (Settings, Environments) before a release"

ruleset="hopssh release tags"
say "Letting only admins create, move or delete tags v* (ruleset \"$ruleset\")"
if [ -z "$(gh api "repos/$repo/rulesets" --jq ".[] | select(.name == \"$ruleset\") | .id")" ]; then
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

say "Keys for $repo, secret halves in $dir"
mkdir -m 700 "$dir"

for name in hopssh-release hopssh-desktop; do
  say "Making the $name key. Choose a password for it (asked twice) and keep it with the key."
  # (The odd expansion: bash 3.2, the Mac's, calls an empty array unset under set -u.)
  minisign -G ${ed25519[@]+"${ed25519[@]}"} -p "$dir/$name.pub" -s "$dir/$name.key"
  chmod 600 "$dir/$name.key"
done

say "Setting the secrets of $env"
gh secret set HOPSSH_RELEASE_KEY --env "$env" <"$dir/hopssh-release.key"
gh secret set HOPSSH_DESKTOP_KEY --env "$env" <"$dir/hopssh-desktop.key"
echo "Now the passwords, one at a time (gh asks; nothing is shown):"
echo "  the password of the hopssh-release key:"
gh secret set HOPSSH_RELEASE_KEY_PASSWORD --env "$env"
echo "  the password of the hopssh-desktop key:"
gh secret set HOPSSH_DESKTOP_KEY_PASSWORD --env "$env"

say "Putting the public halves into the repository"
cp "$dir/hopssh-release.pub" "$release_pub"
cp "$dir/hopssh-desktop.pub" "$desktop_pub"
cat "$release_pub" "$desktop_pub"

say "Done. Next:"
cat <<EOF
  1. Commit $release_pub and $desktop_pub (or say so, and they are committed for you).
  2. Move $dir somewhere offline, and the two passwords with it. Without
     them no update can reach installed devices; with them anyone could
     sign one.
  3. From now on a release waits for you: after make release, open both
     runs in GitHub Actions (Release and Release Desktop) and approve $env
     in each ("Review deployments").
EOF
