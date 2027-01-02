# This profile has a single supported board and a single upgrade format.
# Preserve OpenWrt's fwtool metadata validation and eMMC writer.
. /lib/functions/bootconfig.sh
. /lib/functions/ax-mmc.sh
PART_NAME=firmware
REQUIRE_IMAGE_METADATA=1
RAMFS_COPY_BIN='head seq'

ax_slot() {
 local count slot
 validate_bootconfig_magic "$1" || return 1
 count=$(get_bootconfig_numparts "$1") || return 1
 [ "$count" -ge 7 ] && [ "$count" -le 16 ] || return 1
 # The pinned RE-SS-01 script reads the first byte at offset 148.
 # Require that this really is the rootfs selector and validate all 4 bytes.
 [ "$(get_bootconfig_partidx "$1" rootfs)" = 6 ] || return 1
 slot=$(hexdump -v -s 148 -n 4 -e '1/4 "%u"' "$1") || return 1
 case "$slot" in 0|1) echo "$slot";; *) return 1;; esac
}

ax_layout() {
 local cfg art suffix disk sectors
 cfg=$(ax_mmc_part 0:BOOTCONFIG) && art=$(ax_mmc_part 0:ART) || return 1
 read -r sectors <"/sys/class/block/${art##*/}/size" || return 1
 [ "$sectors" -ge 136 ] || return 1  # calibration offset + 64 KiB
 case "$(ax_slot "$cfg")" in 0) suffix=;; 1) suffix=_1;; *) return 1;; esac
 EMMC_KERN_DEV=$(ax_mmc_part "0:HLOS$suffix") || return 1
 EMMC_ROOT_DEV=$(ax_mmc_part "rootfs$suffix") || return 1
 disk=${cfg%p*}
 [ "${art%p*}" = "$disk" ] && [ "${EMMC_KERN_DEV%p*}" = "$disk" ] &&
  [ "${EMMC_ROOT_DEV%p*}" = "$disk" ] || return 1
 # Refuse overlapping partitions, including unrelated data/calibration areas.
 awk '{
  path=FILENAME; sub(/start$/, "size", path)
  if ((getline size < path) != 1 || $1 <= 0 || size <= 0) exit 1
  close(path)
  for (i=1; i<=n; i++) if ($1 < end[i] && $1+size > begin[i]) exit 1
  n++; begin[n]=$1+0; end[n]=$1+size
 }
 END {if (n < 4) exit 1}' /sys/class/block/"${disk##*/}"p*/start
}

ax_image_headers() {
 local fit
 # The pinned FIT is self-contained. Its big-endian totalsize covers the
 # entire kernel member. SquashFS v4 has a little-endian superblock, with
 # bytes_used at byte 40. Inspect only the headers, never unpack to /tmp.
 fit=$(tar xf "$1" "$2/kernel" -O 2>/dev/null | hexdump -v -n 8 -e '8/1 "%02x"')
 [ "$fit" = "$(printf 'd00dfeed%08x' "$3")" ] || return 1
 tar xf "$1" "$2/root" -O 2>/dev/null | hexdump -v -n 48 -e '1/4 "%u\n"' |
  awk -v size="$4" -v magic="$((0x73717368))" '
   NR==1 && $1==magic {fs=1}
   NR==8 && $1==4 {version=1}
   NR==11 {used=$1}
   END {exit !(NR==12 && fs && version && used>=96 && used<=size && $1==0)}'
}

ax_image_fits() {
 local image="$1" base=sysupgrade-jdcloud_re-ss-01 sizes kernel root reserve backup
 local kernel_bytes root_bytes
 [ -f "$image" ] && fwtool -i /dev/null "$image" || return 1
 # Match the plain tar consumed by emmc_upgrade_tar. No missing, duplicate,
 # foreign or symlink members. Read sizes in bytes from the pinned BusyBox.
 # A failed tar listing must not pass via awk. The target shell is ash.
 # shellcheck disable=SC3040
 sizes=$(set -o pipefail; tar tvf "$image" | awk -v dir="$base/" '
  NF != 6 || $3 !~ /^[0-9]+$/ {bad=1}
  NR==1 && /^d/ && $6==dir {next}
  NR==2 && /^-/ && $6==dir "CONTROL" && $3>0 {next}
  NR==3 && /^-/ && $6==dir "kernel" {k=$3; next}
  NR==4 && /^-/ && $6==dir "root" {r=$3; next}
  {bad=1}
  END {if (bad || NR!=4 || k<40 || k>6291456 || r<512 || r%512) exit 1; print k, r}
 ') || return 1
 kernel_bytes=${sizes% *}
 root_bytes=${sizes#* }
 [ "$(wc -c <"$image")" -ge "$((kernel_bytes + root_bytes + 2560))" ] || return 1
 read -r kernel <"/sys/class/block/${EMMC_KERN_DEV##*/}/size" || return 1
 read -r root <"/sys/class/block/${EMMC_ROOT_DEV##*/}/size" || return 1
 # Reserve at least 4 MiB after the writer's 64 KiB overlay alignment.
 reserve=4194304
 if [ -n "${UPGRADE_BACKUP:-}" ]; then
  [ -f "$UPGRADE_BACKUP" ] || return 1
  backup=$(wc -c <"$UPGRADE_BACKUP") || return 1
  reserve=$((reserve + backup))
 fi
 [ "$kernel_bytes" -le "$((kernel * 512))" ] &&
  [ "$(((root_bytes + 65535) / 65536 * 65536 + reserve))" -le "$((root * 512))" ] &&
  ax_image_headers "$image" "$base" "$kernel_bytes" "$root_bytes"
}

platform_check_image() {
 # OpenWrt maps 74 to a non-forceable validation failure.
 if [ "$(board_name)" != jdcloud,re-ss-01 ] || ! ax_layout; then
  echo "RE-SS-01: cannot verify board, BOOTCONFIG or eMMC layout" >&2
  return 74
 fi
 if ! ax_image_fits "$1"; then
  echo "RE-SS-01: invalid sysupgrade archive or insufficient partition space" >&2
  return 74
 fi
}

platform_do_upgrade() {
 # Stage 2 runs after pivot_root. Recheck with the actual backup in hand.
 platform_check_image "$1" || return 74
 emmc_do_upgrade "$1"
}

platform_copy_config() {
 emmc_copy_config
}
