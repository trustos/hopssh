#!/usr/bin/env bash
# promote-check.sh <commit> <tag> <binaries|desktop> <dir>
#
# Decides whether a tag promotes the artifacts build-main.yml made for its
# commit, instead of building them (release.yml and release-desktop.yml). It
# writes mode=promote (with run-id, and for binaries the image digest) or
# mode=full to $GITHUB_OUTPUT, and exits 0 in both cases: full is the path that
# builds, so any doubt about the build sends the release there.
#
# Each group is judged on its own manifest and job: binaries on the job "Manifest
# of the build" and its manifest (build-manifest), desktop on "Manifest of the
# desktop build" and build-manifest-desktop. The rest of the run is not waited
# for: the desktop jobs may still run when the binaries are promoted, and a desktop
# group whose manifest is not made is built in full. On promote, <dir>/promoted
# holds the group's files as the build made them, which the workflow uploads as
# binaries-promoted or desktop-promoted: the names sign downloads. Every check is
# made before anything is promoted:
#   - the newest run of build-main.yml on the commit has the group's manifest job
#     completed and passed, in its newest attempt (a job still going is not waited
#     for here: the tool waits);
#   - the manifest and the group's artifacts are not expired (retention is 14
#     days, so an older build is built again by the tag);
#   - the manifest's version is the tag, its commit the commit, and its run id
#     and attempt the run's;
#   - the files the artifacts hold are exactly the ones FILES.sha256 lists, with
#     the digests it gives, and they are the files the release expects (the
#     names are held to the workflows by internal/cigate);
#   - each file and the manifest has a GitHub attestation: built by build-main.yml
#     on main, for this commit.
# A desktop build is promoted only when the tag's own build would not sign it:
# the build of main is unsigned. APPLE_SIGNING=true (Apple's secrets are set)
# sends the desktop group to the full path. The desktop crates are the committed
# Cargo.lock's: the build of main and the tag's desktop-audit both take it.
#
# Needs gh with GH_TOKEN, jq, and GITHUB_REPOSITORY (or a checkout of it).
set -euo pipefail

if [ $# -ne 4 ]; then
	echo "usage: scripts/promote-check.sh <commit> <tag> <binaries|desktop> <dir>" >&2
	exit 2
fi
sha=$1 tag=$2 group=$3 dir=$4
# Each group's manifest job (build-main.yml's job name) and the artifact it uploads.
case $group in
binaries) job="Manifest of the build" manifest_art=build-manifest ;;
desktop) job="Manifest of the desktop build" manifest_art=build-manifest-desktop ;;
*)
	echo "promote-check: the group is $group, not binaries or desktop" >&2
	exit 2
	;;
esac
if [[ ! $sha =~ ^[0-9a-f]{40}$ ]]; then
	echo "promote-check: $sha is not a commit" >&2
	exit 2
fi
repo=${GITHUB_REPOSITORY:-$(gh repo view --json nameWithOwner --jq .nameWithOwner)}

set_output() {
	if [ -n "${GITHUB_OUTPUT:-}" ]; then
		printf '%s=%s\n' "$1" "$2" >>"$GITHUB_OUTPUT"
	fi
}
full() {
	echo "promote-check: $group of $tag is built by this release: $*"
	set_output mode full
	exit 0
}
# A tag that is not a release (a pre-release, a branch) is built as before.
if [[ ! $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
	set_output mode full
	echo "promote-check: $tag is not a release tag: built by the tag"
	exit 0
fi
sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$@"
	else
		shasum -a 256 "$@"
	fi
}

if [ "$group" = desktop ] && [ "${APPLE_SIGNING:-}" = true ]; then
	full "Apple's signing secrets are set, and the build of main is not signed"
fi

# The newest run of build-main.yml on the commit: its newest attempt, since a
# rerun keeps the run id and moves its attempt.
runs=$(gh api "repos/$repo/actions/workflows/build-main.yml/runs?head_sha=$sha&branch=main&event=push&per_page=50") ||
	full "could not read the runs of build-main.yml"
run=$(jq -r '[.workflow_runs[]?] | sort_by(.created_at) | last // empty | [.id, .run_attempt, .html_url] | join(" ")' <<<"$runs") ||
	full "the runs of build-main.yml are not a list of runs"
[ -n "$run" ] || full "build-main.yml has no push run on main for $sha"
read -r id attempt url <<<"$run"

arts=$(gh api "repos/$repo/actions/runs/$id/artifacts?per_page=100") ||
	full "could not read the artifacts of run $id"
manifests=$(jq -r --arg m "$manifest_art" '[.artifacts[]? | select(.name == $m)] | length' <<<"$arts") ||
	full "the artifacts of run $id are not a list"
[ "$manifests" -gt 0 ] || full "run $id has no $manifest_art artifact"
groups=$(jq -r --arg g "$group-" '[.artifacts[]? | select(.name | startswith($g))] | length' <<<"$arts")
[ "$groups" -gt 0 ] || full "run $id has no $group artifacts"
expired=$(jq -r --arg g "$group-" --arg m "$manifest_art" '[.artifacts[]? | select(.name == $m or (.name | startswith($g))) | select(.expired == true) | .name] | join(" ")' <<<"$arts")
[ -z "$expired" ] || full "run $id's artifacts have expired ($expired): the build is older than its retention"

# The group's manifest job, in the run's newest attempt: it must have finished and
# passed. The other jobs of the run are not looked at.
jobs=$(gh api "repos/$repo/actions/runs/$id/jobs?per_page=100") ||
	full "could not read the jobs of run $id"
jstate=$(jq -r --arg j "$job" '[.jobs[]? | select(.name == $j)] | last // empty | [.status, (.conclusion // "none")] | join(" ")' <<<"$jobs") ||
	full "the jobs of run $id are not a list of jobs"
[ -n "$jstate" ] || full "run $id has no job named $job"
read -r jstatus jconclusion <<<"$jstate"
[ "$jstatus" = completed ] || full "$job of run $id is $jstatus: $url"
[ "$jconclusion" = success ] || full "$job of run $id did not pass ($jconclusion): $url"

rm -rf "$dir"
mkdir -p "$dir/manifest" "$dir/files"
gh run download "$id" --repo "$repo" --name "$manifest_art" --dir "$dir/manifest" >/dev/null ||
	full "could not download the manifest of run $id"
gh run download "$id" --repo "$repo" --pattern "$group-*" --dir "$dir/files" >/dev/null ||
	full "could not download the $group artifacts of run $id"

manifest=$(find "$dir/manifest" -type f -name MANIFEST | head -n 1)
sums=$(find "$dir/manifest" -type f -name FILES.sha256 | head -n 1)
{ [ -n "$manifest" ] && [ -n "$sums" ]; } || full "the manifest of run $id has no MANIFEST or FILES.sha256"
field() { awk -v k="$1" -F= '$1 == k { sub(/^[^=]*=/, ""); print; exit }' "$manifest"; }
mversion=$(field version)
mcommit=$(field commit)
mrun=$(field run_id)
mattempt=$(field run_attempt)
digest=$(field image_digest)
[ "$mversion" = "$tag" ] || full "the build is version ${mversion:-none}, not $tag: a patch release promotes only the build its tag predicts"
[ "$mcommit" = "$sha" ] || full "the build is of commit ${mcommit:-none}, not $sha"
[ "$mrun" = "$id" ] && [ "$mattempt" = "$attempt" ] ||
	full "the manifest is of run ${mrun:-none} attempt ${mattempt:-none}, not run $id attempt $attempt"
if [ "$group" = binaries ] && ! [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]; then
	full "the manifest names no image digest"
fi

# The files the artifacts hold, by digest, and the files the manifest lists for
# the group. The two must be the same lines.
: >"$dir/actual.sha256"
for a in "$dir"/files/"$group"-*; do
	[ -d "$a" ] || continue
	(cd "$a" && find . -type f | sed 's|^\./||' | LC_ALL=C sort | while IFS= read -r rel; do sha256_of "$rel"; done) >>"$dir/actual.sha256" || full "could not read the files of run $id"
done
LC_ALL=C sort "$dir/actual.sha256" >"$dir/actual.sorted"
case $group in
binaries) awk '$2 ~ /^hop-/' "$sums" ;;
desktop) awk '$2 !~ /^hop-/' "$sums" ;;
esac | LC_ALL=C sort >"$dir/expected.sorted"
if ! cmp -s "$dir/expected.sorted" "$dir/actual.sorted"; then
	differ=$(diff "$dir/expected.sorted" "$dir/actual.sorted" | head -n 4 | tr '\n' ' ' || true)
	full "the $group files do not match the manifest of run $id: $differ"
fi

# The names the release expects: every Go binary of the six targets, and the
# macOS files the release cannot go without. The other desktop files may be
# absent (a platform whose build failed); a name outside these is not released.
names=$(awk '{ print $2 }' "$dir/expected.sorted")
if [ "$group" = binaries ]; then
	for f in hop-agent-linux-amd64 hop-agent-linux-arm64 hop-agent-darwin-amd64 hop-agent-darwin-arm64 \
		hop-agent-windows-amd64.exe hop-agent-windows-arm64.exe \
		hop-server-linux-amd64 hop-server-linux-arm64 hop-server-darwin-amd64 hop-server-darwin-arm64 \
		hop-server-windows-amd64.exe hop-server-windows-arm64.exe; do
		grep -qxF -- "$f" <<<"$names" || full "run $id has no $f"
	done
	unexpected=$(grep -vxE 'hop-(agent|server)-(linux|darwin|windows)-(amd64|arm64)(\.exe)?' <<<"$names" || true)
else
	for f in hopssh-macos-aarch64.app.tar.gz hopssh-macos-aarch64.dmg hopssh-macos-aarch64.dmg.sha256; do
		grep -qxF -- "$f" <<<"$names" || full "run $id has no $f"
	done
	unexpected=$(grep -vxE 'hopssh-macos-aarch64\.(app\.tar\.gz|dmg|dmg\.sha256)|hopssh-windows-(x86_64|aarch64)(\.msi|-setup\.exe)|hopssh-linux-(x86_64|aarch64)\.(deb|rpm|AppImage)|archive/hopssh[-_][^/]+\.(dmg|msi|exe|deb|rpm|AppImage)' <<<"$names" || true)
fi
[ -z "$unexpected" ] || full "run $id holds files the release does not expect: $(tr '\n' ' ' <<<"$unexpected")"

# Each file, and the manifest, has an attestation: built by build-main.yml, from
# main, for this commit. The manifest is attested too, because it names the image
# digest that docker-retag pushes and the checks above read its fields. FILES.sha256
# needs none: the files it lists are attested, and the comparison above matches
# them line for line. The attestation is GitHub's, made by the build's own token.
# The checks are calls to GitHub: eight run at a time, and each failure is listed
# in attfail. The first one named is the one reported.
attfail="$dir/attfail"
: >"$attfail"
{ printf '%s\0' "$manifest"; find "$dir/files" -mindepth 2 -type f -print0; } |
	xargs -0 -P 8 -n 1 sh -c '
		gh attestation verify "$4" --repo "$1" \
			--signer-workflow "$1/.github/workflows/build-main.yml" \
			--source-ref refs/heads/main --source-digest "$2" >/dev/null 2>&1 ||
			echo "$4" >>"$3"
	' sh "$repo" "$sha" "$attfail" || full "could not check the attestations of run $id"
if [ -s "$attfail" ]; then
	full "$(basename "$(head -n 1 "$attfail")") has no attestation of build-main.yml on main for $sha"
fi

mkdir -p "$dir/promoted"
for a in "$dir"/files/"$group"-*; do
	[ -d "$a" ] && cp -R "$a/." "$dir/promoted/"
done
count=$(find "$dir/promoted" -type f | wc -l | tr -d ' ')
set_output mode promote
set_output run-id "$id"
if [ "$group" = binaries ]; then
	set_output digest "$digest"
fi
echo "promote-check: $group of $tag promoted from run $id (attempt $attempt): $count files, each checked against the manifest and attested: $url"
