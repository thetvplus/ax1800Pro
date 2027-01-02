#!/usr/bin/env bash
# Copy only reviewed inputs into a fresh build tree. In particular, no test
# source, local tool binary, symlink or untracked overlay may enter a build.
set -euo pipefail
export LC_ALL=C
dest=$1
if [[ -e "$dest/cmd" || -e "$dest/files" || -e "$dest/go.mod" || -e "$dest/go.sum" ]]; then
 echo 'Firmware staging area is not empty' >&2
 exit 1
fi
# Compare file types too. A symlink with an approved name is still rejected.
find cmd/axctl files go.mod go.sum ! -type d ! \( -type f -name '*_test.go' -path 'cmd/axctl/*' \) -printf '%y %p\n' |
 sort | diff -u <(sed 's/^/f /' scripts/firmware.files) -
while IFS= read -r file; do
 install -D -m 644 "$file" "$dest/$file"
done <scripts/firmware.files
