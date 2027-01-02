#!/bin/sh
# Optional Linux-only integration test. Run in a private mount namespace.
# The only volume formatted here is a new sparse regular file in mktemp.
# Compile with: go test -c -o /tmp/ax-drive.test ./cmd/axctl
# Run with: sudo sh tests/drive-power.sh /tmp/ax-drive.test
set -eu
if [ "$(id -u)" != 0 ] || [ "$#" != 1 ] || [ ! -f "$1" ]; then
 echo "Requires a Linux test executable, loop mounts and root" >&2
 exit 2
fi
if [ "${AX_MOUNT_NS:-}" != private ]; then
 exec unshare --mount --propagation private env AX_MOUNT_NS=private sh "$0" "$1"
fi
export LC_ALL=C
work=$(mktemp -d /tmp/ax-drive.XXXXXXXX)
disk=$work/volume
cut=$work/snapshot
mnt=$work/mnt
# Called by the EXIT trap.
# shellcheck disable=SC2317
cleanup() {
 if mountpoint -q "$mnt"; then umount "$mnt" || return 1; fi
 rm -rf -- "$work"
}
trap cleanup EXIT
chmod 711 "$work"
mkdir "$mnt"
install -m 755 "$1" "$work/ax.test"
truncate -s 64M "$disk"
mkfs.ext4 -q -E lazy_itable_init=0,lazy_journal_init=0 "$disk"
failed=0
for op in file folder move remove feeds-stop nodes-stop drive-key exit-hint hosts-off hosts-on hosts-clear hosts-recover profile-recover; do
 mount -o loop,nodev,nosuid,noexec,noatime "$disk" "$mnt"
 mkdir "$mnt/$op"
 chown 65534:65534 "$mnt/$op"
 export AX_DRIVE_POWER_CASE="$op" AX_DRIVE_POWER_DIR="$mnt/$op"
 setpriv --reuid=65534 --regid=65534 --clear-groups --no-new-privs \
  "$work/ax.test" -test.run '^TestDrivePowerFixture$' -test.count=1
 # Read the backing file BEFORE unmount. This excludes the mounted
 # filesystem's dirty page cache but includes the committed journal.
 dd if="$disk" of="$cut" bs=1M status=none
 dir=$(basename "$mnt/$op"/case-*)
 umount "$mnt"
 e2fsck -E journal_only -p "$cut" || test "$?" = 1
 e2fsck -fn "$cut" >"$work/check" 2>&1 || { cat "$work/check"; exit 1; }
 mount -o loop,ro,noload,nodev,nosuid,noexec "$cut" "$mnt"
 base=$mnt/$op/$dir
 ok=0
 if [ -d "$base/docs" ]; then
  case "$op" in
   file) [ "$(cat "$base/docs/new" 2>/dev/null)" = committed ] &&
    [ "$(stat -c %h "$base/docs/new")" = 1 ] && [ ! -e "$base/.ax-upload" ] && ok=1;;
   folder) [ -d "$base/docs/newdir" ] && ok=1;;
   move) [ ! -e "$base/docs/old" ] && [ "$(cat "$base/moved" 2>/dev/null)" = before ] && ok=1;;
   remove) [ ! -e "$base/docs/old" ] && ok=1;;
   feeds-stop) [ ! -e "$base/docs/feeds.json" ] && ok=1;;
   nodes-stop) [ ! -e "$base/docs/subscription.json" ] && ok=1;;
   drive-key) [ ! -e "$base/docs/drive.key" ] && ok=1;;
   exit-hint) [ "$(stat -c %a "$base/docs/exit-hint.json")" = 600 ] &&
    [ "$(cat "$base/docs/exit-hint.json")" = '{"At":1800000000,"Pool":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","Slot":2,"Seen":"Aw=="}' ] && ok=1;;
   hosts-off) [ ! -e "$base/active/block" ] && [ -s "$base/disabled" ] && ok=1;;
   hosts-on) [ -s "$base/active/block" ] && [ ! -e "$base/disabled" ] && ok=1;;
   hosts-clear) [ ! -e "$base/active/block" ] && [ ! -e "$base/disabled" ] && ok=1;;
   hosts-recover) grep -q 'block\.example\.org' "$base/active/block" && [ ! -e "$base/.previous" ] && ok=1;;
   profile-recover) [ -s "$base/docs/current.json" ] && cmp -s "$base/docs/current.json" "$base/docs/previous.json" && ok=1;;
  esac
 fi
 umount "$mnt"
 if [ "$ok" = 1 ]; then
  echo "Recovered acknowledged $op"
 else
  echo "Lost acknowledged $op" >&2
  failed=1
 fi
done
exit "$failed"
