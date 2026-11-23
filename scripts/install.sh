#!/usr/bin/env bash
# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

#
# Builds the ACXD Terraform provider from source and installs it into Terraform's implied local
# mirror, so a plain `terraform init` finds it with no CLI configuration.
#
# This project does not publish prebuilt binaries. The tagged source is fetched through the Go
# module proxy and verified against the public Go checksum database (sum.golang.org) before it is
# built, and every dependency is verified the same way. So what you install is exactly the released
# source, built on your machine.
#
# Usage:
#   ./install.sh                     # latest release
#   ./install.sh v1.1.0              # a specific release (1.1.0 works too)
#   ALL_PLATFORMS=1 ./install.sh     # every os/arch, for a multi-platform lock file
#   PLUGIN_DIR=/tmp/x ./install.sh   # somewhere else (then point a filesystem_mirror at it)
#   ACXD_SOURCE_DIR=. ./install.sh   # build a local checkout instead (development only)
#
# Requires Go 1.21 or newer on PATH. The exact Go toolchain each release names in its go.mod is used
# for the build (Go downloads and verifies it if you do not have it), which makes the build
# reproducible: everyone who installs the same version gets the same binary, so Terraform lock-file
# hashes agree across a team.
#
# The provider is installed under its registry address, registry.terraform.io/amazon-connect/acxd,
# so configurations written against this install keep working unchanged if the provider is later
# installed from the Terraform Registry.

set -euo pipefail

VERSION="${1:-latest}"

# The provider address. Must match main.go's `Address:`. Terraform looks under exactly this path and
# silently finds nothing if they disagree.
HOSTNAME="registry.terraform.io"
NAMESPACE="amazon-connect"
TYPE="acxd"

MODULE="${ACXD_MODULE:-github.com/amazon-connect/terraform-provider-acxd}"
SOURCE_DIR="${ACXD_SOURCE_DIR:-}"

die() { printf '\nerror: %s\n' "$*" >&2; exit 1; }

command -v go >/dev/null 2>&1 || die "Go is required but not on PATH.
  Install Go 1.21 or newer from https://go.dev/dl/ (the build fetches the exact toolchain it needs)."

# GOTOOLCHAIN, which pins the build toolchain below, needs Go 1.21+.
gover=$(go env GOVERSION)                 # e.g. go1.26.11
gover=${gover#go}; gmaj=${gover%%.*}; grest=${gover#*.}; gmin=${grest%%.*}
if [ "$gmaj" -lt 1 ] || { [ "$gmaj" -eq 1 ] && [ "${gmin%%[!0-9]*}" -lt 21 ]; }; then
  die "Go $gover is too old; Go 1.21 or newer is required."
fi

# INTEGRITY. Downloads must be verified against the Go checksum database. These settings would
# switch that off for some or all modules, so clear them for this script's go commands only.
export GOSUMDB=sum.golang.org GONOSUMDB= GONOSUMCHECK= GOPRIVATE= GOINSECURE= GOFLAGS=-mod=readonly
[ "$(go env GOPROXY)" = "off" ] && die "GOPROXY=off: the source cannot be fetched. Unset it, or use ACXD_SOURCE_DIR."

# Terraform's platform naming, which is Go's, and not what `uname` prints.
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$(uname -m)" in
  x86_64|amd64) arch="amd64" ;;
  arm64|aarch64) arch="arm64" ;;
  *) die "unsupported architecture: $(uname -m)" ;;
esac
case "$os" in
  darwin|linux) ;;
  mingw*|msys*|cygwin*) os="windows" ;;
  *) die "unsupported OS: $os" ;;
esac

orig=$PWD
work=$(mktemp -d)
# Module-cache files are read-only; make them writable so the cleanup can remove them.
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
# Module queries run outside any module, so a go.mod in the caller's directory cannot affect them.
cd "$work"

if [ -n "$SOURCE_DIR" ]; then
  src=$(cd "$orig" && cd "$SOURCE_DIR" && pwd) || die "ACXD_SOURCE_DIR=$SOURCE_DIR is not a directory"
  [ -f "$src/go.mod" ] || die "$src has no go.mod"
  [ "$VERSION" = "latest" ] && VERSION="0.0.0-local"
  bare="${VERSION#v}"
  echo "building ${TYPE} ${bare} from local source ${src} (development build, not a release)"
else
  if [ "$VERSION" = "latest" ]; then
    VERSION=$(go list -m -f '{{.Version}}' "${MODULE}@latest" 2>"$work/err") \
      || die "could not determine the latest release of ${MODULE}:
$(cat "$work/err")"
  fi
  bare="${VERSION#v}"
  VERSION="v${bare}"
  # `go mod download` verifies the module's content hash against sum.golang.org before it unpacks
  # anything, and fails rather than proceeding if the hash is unknown or does not match. It runs
  # against an empty module cache, so a copy cached earlier (perhaps with verification switched off)
  # can never stand in for a verified download.
  if ! dl=$(GOMODCACHE="$work/modcache" GOFLAGS="-mod=readonly -modcacherw" \
            go mod download -json "${MODULE}@${VERSION}" 2>&1); then
    msg=$(printf '%s\n' "$dl" | sed -n 's/^[[:space:]]*"Error": "\(.*\)",\{0,1\}$/\1/p')
    die "could not download ${MODULE}@${VERSION}: ${msg:-$dl}
  Check the version exists: https://${MODULE}/releases"
  fi
  src=$(printf '%s\n' "$dl" | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",\{0,1\}$/\1/p')
  [ -n "$src" ] && [ -f "$src/go.mod" ] || die "download of ${MODULE}@${VERSION} returned no source directory"
  sum=$(printf '%s\n' "$dl" | sed -n 's/^[[:space:]]*"Sum": "\(.*\)",\{0,1\}$/\1/p')
  echo "fetched ${MODULE}@${VERSION}"
  echo "  verified against sum.golang.org: ${sum}"
fi

# The exact toolchain the release declares: the `toolchain` line if present, else the `go` line.
want=$(sed -n 's/^toolchain[[:space:]]\{1,\}\(go[0-9.]*\).*/\1/p' "$src/go.mod" | head -1)
[ -n "$want" ] || want="go$(sed -n 's/^go[[:space:]]\{1,\}\([0-9.]*\).*/\1/p' "$src/go.mod" | head -1)"
[ "$want" != "go" ] || die "could not read the Go version from $src/go.mod"
export GOTOOLCHAIN="$want"

# Dependencies: the release's go.sum is part of the verified source, so checking the module cache
# against it means every dependency is the one the release was built and tested with.
(cd "$src" && go mod verify >/dev/null 2>"$work/verify") \
  || die "dependency verification against the release's go.sum failed:
$(cat "$work/verify")"
echo "  dependencies verified against the release's go.sum"

MIRROR="${PLUGIN_DIR:-$HOME/.terraform.d/plugins}"

# build_one <os> <arch> - build one platform into the mirror.
build_one() {
  _os=$1; _arch=$2
  _ext=""; [ "$_os" = "windows" ] && _ext=".exe"
  _dir="${MIRROR}/${HOSTNAME}/${NAMESPACE}/${TYPE}/${bare}/${_os}_${_arch}"
  printf 'building %s %s (%s_%s) with %s\n  -> %s\n' "$TYPE" "$bare" "$_os" "$_arch" "$GOTOOLCHAIN" "$_dir"
  mkdir -p "$_dir"
  # -trimpath and -buildvcs=false keep machine-specific paths and checkout state out of the binary,
  # which is what makes two builds of the same version byte-identical.
  (cd "$src" && CGO_ENABLED=0 GOOS="$_os" GOARCH="$_arch" go build -trimpath -buildvcs=false \
      -ldflags "-s -w -X main.version=${bare}" \
      -o "${_dir}/terraform-provider-${TYPE}_v${bare}${_ext}" .) \
    || die "build failed for ${_os}_${_arch}"
}

# ALL_PLATFORMS=1 populates the mirror for every target. `terraform providers lock` can only hash
# platforms it can find, so a team committing a lock file for mixed macOS/Linux/Windows needs them all.
if [ "${ALL_PLATFORMS:-0}" = "1" ]; then
  for combo in darwin_amd64 darwin_arm64 linux_amd64 linux_arm64 windows_amd64; do
    build_one "${combo%%_*}" "${combo##*_}"
  done
else
  build_one "$os" "$arch"
fi

cat <<EOF

done. Add this to your configuration:

    terraform {
      required_providers {
        ${TYPE} = {
          source  = "${NAMESPACE}/${TYPE}"
          version = "${bare}"
        }
      }
    }

then set your region and API token and run terraform init:

    export ACXD_REGION=<the region of your Amazon Connect instance>
    export ACXD_SDK_API_TOKEN=<an acxd_live_... API token>

    terraform init

No provider_installation block is needed: Terraform searches ~/.terraform.d/plugins as an implied
local mirror. See the README for getting an API token.
EOF
