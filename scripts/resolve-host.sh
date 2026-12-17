#!/usr/bin/env bash
# Resolve which Ptah the live tests build as the host.
#
#   scripts/resolve-host.sh master    the head of Ptah's master branch
#   scripts/resolve-host.sh release   the newest published Ptah release whose
#                                     provider contract this provider can run on
#   scripts/resolve-host.sh release --required
#                                     the same, and fail when none qualifies:
#                                     the release workflow tests a release only
#                                     against a released Ptah that can run it
#   scripts/resolve-host.sh ref       the host ref .github/host-ref names: its
#                                     first line that is neither blank nor a
#                                     comment; skip=true without the file
#   scripts/resolve-host.sh REF       the commit a branch, tag or commit of
#                                     stokaro/ptah names, such as a pull
#                                     request's branch
#
# A release qualifies when its contract major equals the provider's minimum
# major and its minor is at least the provider's minimum minor. The host's
# contract is the one its pinned provider-sdk speaks: Revision is the major,
# ContractMinor the minor (absent in SDKs that predate minor versions, so 0).
#
# A named ref is resolved to its full commit, which the checkout takes whether
# the ref is a branch, a tag or an abbreviated commit, and the log names. A ref
# that names no commit fails the leg rather than skipping it: the leg exists
# because someone asked for that host.
#
# Writes ref=<git ref> and skip=false to $GITHUB_OUTPUT, or skip=true when no
# release qualifies yet or no .github/host-ref names a ref. With --required,
# no qualifying release is an error rather than skip=true.
set -euo pipefail

usage='usage: resolve-host.sh master|release [--required]|ref|REF'
mode=${1:?$usage}
required=false
if [[ $# -eq 2 && "$mode" == release && "$2" == --required ]]; then
	required=true
elif [[ $# -ne 1 ]]; then
	printf '%s\n' "$usage" >&2
	exit 2
fi
out=${GITHUB_OUTPUT:-/dev/stdout}

if [[ "$mode" == ref ]]; then
	if [[ ! -f .github/host-ref ]]; then
		printf 'skip=true\n' >>"$out"
		exit 0
	fi
	mode=$(grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' .github/host-ref | head -n 1 | tr -d '[:space:]' || true)
	if [[ -z "$mode" ]]; then
		printf '.github/host-ref names no host ref\n' >&2
		exit 2
	fi
fi
if [[ "$mode" == master ]]; then
	printf 'ref=master\nskip=false\n' >>"$out"
	exit 0
fi
if [[ "$mode" != release ]]; then
	# A git ref of the characters branch names and commits use; the value
	# reaches an API path, so nothing else is let through.
	if ! [[ "$mode" =~ ^[A-Za-z0-9][A-Za-z0-9._/-]*$ && "$mode" != *..* ]]; then
		printf 'host ref %q is not a branch, tag or commit name\n' "$mode" >&2
		exit 2
	fi
	if ! commit=$(gh api "repos/stokaro/ptah/commits/$mode" --jq '.sha'); then
		printf 'host ref %q names no commit of stokaro/ptah\n' "$mode" >&2
		exit 1
	fi
	printf 'host ref %s is commit %s\n' "$mode" "$commit" >&2
	printf 'ref=%s\nskip=false\n' "$commit" >>"$out"
	exit 0
fi

manifest=$(go run ./cmd/provider-manifest -version 0.0.0)
want_major=$(jq -r '.min_contract.major' <<<"$manifest")
want_minor=$(jq -r '.min_contract.minor' <<<"$manifest")

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# Highest version first; drafts and prereleases are not releases users
# install. The API lists releases by creation date, so a patch release of an
# older line, such as v0.35.2 published after v0.40.0, would come first and
# stand in for the newest release.
tags=$(gh api 'repos/stokaro/ptah/releases?per_page=30' \
	--jq '[.[] | select((.draft | not) and (.prerelease | not)) | .tag_name
		| select(test("^v[0-9]+\\.[0-9]+\\.[0-9]+$"))]
		| sort_by(ltrimstr("v") | split(".") | map(tonumber)) | reverse | .[]')

while read -r tag; do
	[[ -n "$tag" ]] || continue
	gomod=$(gh api "repos/stokaro/ptah/contents/go.mod?ref=$tag" --jq '.content' | base64 -d)
	# A release requires the SDK as ptah.run/provider-sdk. Releases up to Ptah
	# v0.25.0 require it under the path SDK releases up to v0.39.0 declare.
	sdk_module=ptah.run/provider-sdk
	sdk=$(awk -v module="$sdk_module" '$1 == module { print $2; exit }' <<<"$gomod")
	if [[ -z "$sdk" ]]; then
		sdk_module=github.com/stokaro/ptah/provider-sdk
		sdk=$(awk -v module="$sdk_module" '$1 == module { print $2; exit }' <<<"$gomod")
	fi
	if [[ -z "$sdk" ]]; then
		# Older releases predate executable providers.
		printf 'release %s pins no provider-sdk\n' "$tag" >&2
		break
	fi
	dir=$(cd "$work" && GOFLAGS=-mod=mod go mod download -json "$sdk_module@$sdk" | jq -r '.Dir')
	major=$(grep -hoE 'const Revision uint32 = [0-9]+' "$dir"/provider/*.go | grep -oE '[0-9]+$' | head -1)
	minor=$(grep -hoE 'const ContractMinor uint32 = [0-9]+' "$dir"/provider/*.go | grep -oE '[0-9]+$' | head -1 || true)
	minor=${minor:-0}
	printf 'release %s speaks contract %s.%s; this provider needs %s.%s\n' "$tag" "$major" "$minor" "$want_major" "$want_minor" >&2
	if [[ "$major" == "$want_major" && "$minor" -ge "$want_minor" ]]; then
		printf 'ref=%s\nskip=false\n' "$tag" >>"$out"
		exit 0
	fi
	# Contracts only grow, so an older release cannot speak a newer major.
	if [[ "$major" -lt "$want_major" ]]; then
		break
	fi
done <<<"$tags"

if [[ "$required" == true ]]; then
	printf '::error::No published Ptah release speaks contract %s.%s or a later minor of it, so no released Ptah can install this provider.\n' "$want_major" "$want_minor"
	exit 1
fi
printf '::notice::No published Ptah release speaks contract %s.%s or a later minor of it; the release leg is skipped.\n' "$want_major" "$want_minor"
printf 'skip=true\n' >>"$out"
