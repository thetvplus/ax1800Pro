#!/usr/bin/env bash
# Build the same pinned upstream source and module graph for tests and hardware.
set -euo pipefail
case "${1:-}" in arm64|amd64) ;; *) exit 2 ;; esac
dest=$(realpath -m "$2")
repo=$(cd "$(dirname "$0")/.." && pwd)
src=${AX_CACHE:-"$repo/cache"}
version=v1.19.36
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export GOWORK=off GOTOOLCHAIN=local GOOS=linux CGO_ENABLED=0 GOARCH="$1"
[[ $(go env GOVERSION) == go1.27.5 ]] || { echo 'Need Go 1.27.5' >&2; exit 1; }
cd "$src"
awk -v file="mihomo-$version.zip" '$2==file' "$repo/sources.sha256" | sha256sum -c -
python3 -m zipfile -e "mihomo-$version.zip" "$tmp"
cd "$tmp/github.com/metacubex/mihomo@$version"
cp "$repo/scripts/mihomo.mod" go.mod
cp "$repo/scripts/mihomo.sum" go.sum
# Apply the local UDP buffer, DoH exit and shared CDN changes only to
# the pinned archive in the temporary tree, never to the shared cache.
patch --batch --forward --fuzz=0 -s -p1 < "$repo/scripts/mihomo.patch"
go build -mod=readonly -buildvcs=false -tags=with_gvisor -trimpath \
 -ldflags="-s -w -X github.com/metacubex/mihomo/constant.Version=$version-ax7 -X github.com/metacubex/mihomo/constant.BuildTime=2027-01-01" \
 -o "$tmp/mihomo" .
cmp "$repo/scripts/mihomo.sum" go.sum
go mod verify
install -m 755 "$tmp/mihomo" "$dest"
