#!/usr/bin/env bash
# Download a published Ptah release for the platform this runs on, as a user
# installs it, and print the path of its ptah binary.
#
#   scripts/download-ptah.sh TAG DIR
#
# TAG is a release of stokaro/ptah, such as the one
# `scripts/resolve-host.sh release --required` selects. The archive is checked
# against the release's checksums.txt before it is unpacked into DIR. Runs on
# Linux, macOS and the Git Bash of a Windows runner; needs gh, with GH_TOKEN
# set on a runner. PTAH_DOWNLOAD_OS and PTAH_DOWNLOAD_ARCH name the platform
# when uname cannot: the Git Bash of a Windows arm64 runner may be an amd64
# build and report x86_64.
set -euo pipefail

tag=${1:?usage: download-ptah.sh TAG DIR}
dir=${2:?usage: download-ptah.sh TAG DIR}

case "${PTAH_DOWNLOAD_OS:-$(uname -s)}" in
Linux | linux) os=linux ;;
Darwin | darwin) os=darwin ;;
MINGW* | MSYS* | CYGWIN* | windows) os=windows ;;
*)
	printf 'no Ptah release archive for the operating system %s\n' "$(uname -s)" >&2
	exit 2
	;;
esac
case "${PTAH_DOWNLOAD_ARCH:-$(uname -m)}" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*)
	printf 'no Ptah release archive for the architecture %s\n' "$(uname -m)" >&2
	exit 2
	;;
esac

archive="ptah_${tag#v}_${os}_${arch}.tar.gz"
binary=ptah
if [[ "$os" == windows ]]; then
	archive="${archive%.tar.gz}.zip"
	binary=ptah.exe
fi

mkdir -p "$dir"
gh release download "$tag" --repo stokaro/ptah --pattern "$archive" --pattern checksums.txt --dir "$dir" --clobber

want=$(awk -v name="$archive" '$2 == name || $2 == "*" name { print $1 }' "$dir/checksums.txt")
if [[ -z "$want" ]]; then
	printf 'checksums.txt of Ptah %s lists no %s\n' "$tag" "$archive" >&2
	exit 1
fi
# The archive is read from standard input. Given a file name that holds a
# backslash, as a Windows runner's temporary directory does, GNU sha256sum
# escapes the name and starts its line with a backslash, which would become
# part of the digest read here.
if command -v sha256sum >/dev/null; then
	got=$(sha256sum <"$dir/$archive" | awk '{ print $1 }')
else
	got=$(shasum -a 256 <"$dir/$archive" | awk '{ print $1 }')
fi
if [[ "$got" != "$want" ]]; then
	printf '%s has digest %s; checksums.txt of Ptah %s lists %s\n' "$archive" "$got" "$tag" "$want" >&2
	exit 1
fi

case "$archive" in
*.zip)
	if command -v unzip >/dev/null; then
		unzip -o -q "$dir/$archive" "$binary" -d "$dir"
	else
		7z x -y -o"$dir" "$dir/$archive" "$binary" >/dev/null
	fi
	;;
*) tar -xzf "$dir/$archive" -C "$dir" "$binary" ;;
esac

"$dir/$binary" version >&2
printf '%s\n' "$dir/$binary"
