#!/bin/sh
# Upgrade a standalone oonfeeWRT controller binary in place.
#
#   sh upgrade.sh [-v VERSION] [-b PATH_TO_oonfeewrtd]
#
# VERSION defaults to the latest published release. PATH defaults to the first
# oonfeewrtd on PATH. The script downloads the release archive and SHA256SUMS
# over HTTPS, refuses a checksum mismatch, keeps the current binary beside the
# new one as oonfeewrtd.previous, and swaps with a rename in the same directory.
#
# It never runs the binary, never reads or guesses the data directory, and never
# stops or starts a service. Restarting is left to you.
#
# OONFEE_UPGRADE_BASE_URL and OONFEE_UPGRADE_API_URL exist for testing against a
# local mirror. Setting either also allows file:// URLs.
set -eu

REPO=aiden0rchad/oonfeeWRT
BASE_URL=${OONFEE_UPGRADE_BASE_URL:-https://github.com/$REPO/releases/download}
API_URL=${OONFEE_UPGRADE_API_URL:-https://api.github.com/repos/$REPO/releases/latest}
if [ -n "${OONFEE_UPGRADE_BASE_URL:-}${OONFEE_UPGRADE_API_URL:-}" ]; then
  PROTO='=https,file'
else
  PROTO='=https'
fi

die() {
  printf 'upgrade: %s\n' "$*" >&2
  exit 1
}

usage() {
  printf 'usage: sh upgrade.sh [-v VERSION] [-b PATH_TO_oonfeewrtd]\n'
}

version=
bin=
while getopts v:b:h opt; do
  case $opt in
    v) version=$OPTARG ;;
    b) bin=$OPTARG ;;
    h) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
done
shift $((OPTIND - 1))
[ $# -eq 0 ] || { usage >&2; exit 2; }

command -v curl >/dev/null 2>&1 || die "curl is required"
command -v tar >/dev/null 2>&1 || die "tar is required"
if command -v sha256sum >/dev/null 2>&1; then
  sha256() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$1" | awk '{print $1}'; }
else
  die "sha256sum or shasum is required"
fi

# The release archives are named oonfeewrt_<version>_<os>_<arch>.tar.gz
# (tools/release-build.sh).
case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) die "unsupported operating system: $(uname -s)" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) die "unsupported architecture: $(uname -m)" ;;
esac

# Find the installed binary.
if [ -z "$bin" ]; then
  bin=$(command -v oonfeewrtd 2>/dev/null || true)
  [ -n "$bin" ] || die "oonfeewrtd is not on PATH; pass its path with -b"
fi
# Replace the file a symlink points to, not the link.
hops=0
while [ -L "$bin" ]; do
  hops=$((hops + 1))
  [ "$hops" -le 10 ] || die "too many symbolic links at $bin"
  target=$(readlink "$bin")
  case $target in
    /*) bin=$target ;;
    *) bin=$(dirname "$bin")/$target ;;
  esac
done
[ -f "$bin" ] || die "$bin is not a file"
dir=$(cd "$(dirname "$bin")" && pwd -P)
name=$(basename "$bin")
bin=$dir/$name
[ -w "$dir" ] || die "cannot write to $dir; run this script with a user that can, for example with sudo"

curl_get() {
  curl --fail --silent --show-error --location --retry 2 \
    --proto "$PROTO" --proto-redir "$PROTO" "$@"
}

# Resolve the target version.
if [ -z "$version" ]; then
  body=$(curl_get -H 'Accept: application/vnd.github+json' "$API_URL") ||
    die "could not look up the latest release; pass a version with -v"
  version=$(printf '%s\n' "$body" |
    sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
  [ -n "$version" ] || die "the latest release has no tag name; pass a version with -v"
fi
case $version in
  v[0-9]*) ;;
  [0-9]*) version=v$version ;;
esac
case $version in
  v[0-9]*.[0-9]*.[0-9]*) ;;
  *) die "version must look like v1.2.3: $version" ;;
esac
case $version in
  *[!0-9A-Za-z.+-]*) die "version has unexpected characters: $version" ;;
esac

asset=oonfeewrt_${version#v}_${os}_${arch}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/oonfeewrt-upgrade.XXXXXX") || die "could not create a temporary directory"
# The staged copies live beside the binary so the final rename stays on one
# filesystem; remove them on any exit.
new=$dir/.$name.new.$$
prev=$dir/.$name.prev.$$
trap 'rm -rf "$tmp"; rm -f "$new" "$prev"' EXIT HUP INT TERM

printf 'Downloading oonfeeWRT %s for %s/%s\n' "$version" "$os" "$arch"
curl_get -o "$tmp/$asset.tar.gz" "$BASE_URL/$version/$asset.tar.gz" ||
  die "could not download $asset.tar.gz for $version"
curl_get -o "$tmp/SHA256SUMS" "$BASE_URL/$version/SHA256SUMS" ||
  die "could not download SHA256SUMS for $version"

want=$(awk -v f="$asset.tar.gz" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/SHA256SUMS")
[ -n "$want" ] || die "SHA256SUMS has no entry for $asset.tar.gz"
got=$(sha256 "$tmp/$asset.tar.gz")
[ "$got" = "$want" ] || die "checksum mismatch for $asset.tar.gz (expected $want, got $got); nothing was changed"
printf 'Checksum verified.\n'

mkdir "$tmp/x"
tar -xzf "$tmp/$asset.tar.gz" -C "$tmp/x" "$asset/oonfeewrtd" ||
  die "$asset.tar.gz does not contain $asset/oonfeewrtd"
[ -f "$tmp/x/$asset/oonfeewrtd" ] || die "extracted oonfeewrtd is not a file"

if [ "$(sha256 "$tmp/x/$asset/oonfeewrtd")" = "$(sha256 "$bin")" ]; then
  printf '%s is already %s. Nothing was changed.\n' "$bin" "$version"
  exit 0
fi

# Stage both files first, then rename. If anything fails before the last
# rename, the installed binary is untouched.
cp "$tmp/x/$asset/oonfeewrtd" "$new"
chmod 755 "$new"
cp "$bin" "$prev"
mv -f "$prev" "$dir/$name.previous"
mv -f "$new" "$bin"

cat <<MSG

Installed oonfeeWRT $version at $bin
The binary it replaced is at $dir/$name.previous

Next: restart the controller with your service manager or however you start it.
On start it copies the database and keyring into the pre-upgrade folder in its
data directory and logs that folder's path. The database migration is one-way.

To go back: stop the controller, then
  mv -f "$dir/$name.previous" "$bin"
and restore the database and keyring from the pre-upgrade folder the controller
logged at its first start. Then start the controller again.
MSG
