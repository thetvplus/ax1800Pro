#!/usr/bin/env bash
# Build on native Linux storage (also from a Windows checkout under WSL).
set -euo pipefail
cd "$(dirname "$0")/.."
repo="$PWD"
src="${AX_CACHE:-$repo/cache}"
target=${1:-upgrade}
case "$target" in upgrade|ram) ;; *) echo 'Usage: build.sh [upgrade|ram]' >&2; exit 2;; esac
out="$(realpath -m "${AX_OUT:-$repo/dist}")/$target"
if [[ -e "$out" || -L "$out" ]]; then
 echo "Output already exists: $out. Set AX_OUT to a new parent to preserve credentials." >&2
 exit 1
fi
export GOWORK=off GOENV=off GOFLAGS='' GOTOOLCHAIN=local
work=$(mktemp -d "${TMPDIR:-/tmp}/ax1800.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
profile=jdcloud_re-ss-01
builder=openwrt-imagebuilder-qualcommax-ipq60xx.Linux-x86_64
stock=openwrt-qualcommax-ipq60xx-jdcloud_re-ss-01-initramfs-uImage.itb
bash scripts/stage.sh "$work"
# No moving package feed is consulted after this point.
(cd "$src"; sha256sum -c "$repo/sources.sha256" --quiet)
export LC_ALL=C
export SOURCE_DATE_EPOCH=1798490773
# Host tools belong to the builder, including inside a single-UID namespace.
tar --no-same-owner --zstd -xf "$src/$builder.tar.zst" -C "$work"
ib="$work/$builder"
# Fix a syntax error in this snapshot's unused opkg branch: then ; -> then : ;
# shellcheck disable=SC2016
sed -i 's/$(if $(IB),,awk -i inplace/$(if $(IB),:,awk -i inplace/' "$ib/include/rootfs.mk"
: > "$ib/repositories"
while read -r _ file; do
 case "$file" in apk/*.apk) cp "$src/$file" "$ib/packages/";; esac
done < sources.sha256
stage="$work/files"
find "$stage" -type d -exec chmod 755 {} +
find "$stage" -type f -exec chmod 644 {} +
chmod 755 "$stage"/etc/{init.d,uci-defaults}/* "$stage"/usr/libexec/*
mkdir -p "$stage"/usr/bin
install -m 644 "$src"/cn-{geosite,geoip}.mrs "$stage/usr/share/axgate/"
bash scripts/mihomo.sh arm64 "$stage/usr/bin/mihomo"
(cd "$work" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -mod=readonly -buildvcs=false -trimpath -ldflags='-s -w' -o "$stage/usr/libexec/axctl" ./cmd/axctl)
# A fresh build always gets unique passwords. Never upload the resulting firmware or access card.
mkdir "$work/base"
# The base-files package is inside the hash-locked ImageBuilder. Derive the
# shadow file from its template before post-install scripts add service accounts.
"$ib/staging_dir/host/bin/apk" extract --allow-untrusted --destination "$work/base" "$ib"/packages/base-files-*.apk
# Keep the stock pivot and reboot paths. A refused stage-2 validation must
# skip config copying and must never be logged as a completed upgrade.
# shellcheck disable=SC2016
sed -e '/^if type .platform_do_upgrade./,/^fi$/c\if platform_do_upgrade "$IMAGE"; then' \
    -e '/^v "Upgrade completed"$/a\else\n v "Upgrade failed or refused. Skipping configuration copy."\nfi' \
    -e '/^if \[ -n "\$UPGRADE_BACKUP"/,/^v "Upgrade completed"$/s/^./\t&/' \
    "$work/base/lib/upgrade/do_stage2" > "$stage/lib/upgrade/do_stage2"
sh -n "$stage/lib/upgrade/do_stage2"
chmod 755 "$stage/lib/upgrade/do_stage2"
# The pinned network, wireless and spanning tree services allow unlimited core dumps in
# /tmp. Limit only these instances, preserving their jails and respawn policy.
mkdir "$work/init"
for pkg in netifd hostapd-common ustp luci-base luci-mod-status luci-mod-system luci-mod-network luci-theme-bootstrap; do
 "$ib/staging_dir/host/bin/apk" extract --allow-untrusted --destination "$work/init" "$ib"/packages/"$pkg"-*.apk
done
python3 scripts/log_views.py "$work/init" "$stage"
python3 scripts/luci_menu.py "$work/init" "$stage"
for service in network wpad ustpd; do
 sed 's/procd_set_param limits core="unlimited"/procd_set_param limits core="0 0"/' \
  "$work/init/etc/init.d/$service" > "$stage/etc/init.d/$service"
 chmod 755 "$stage/etc/init.d/$service"
done
python3 scripts/access.py "$stage" "$work" "$target"
# axdrive has only STOP=13. Disabling it here also removes its shutdown hook,
# leaving its volume open when K90umount runs.
# No bootcount handler for RE-SS-01 or userspace GPIO switches in this profile.
# As in OpenWrt 5fd04efff2, let this kernel set EDMA affinity per queue.
# The legacy boot helper only retries obsolete single-queue IRQ names.
# ImageBuilder splits PATH on whitespace. Windows paths inherited through
# WSL can become relative entries, which find -execdir correctly refuses.
IFS=: read -ra bins <<< "$PATH"
builder_path=
for bin in "${bins[@]}"; do
 [[ "$bin" == /* && "$bin" != *[[:space:]]* ]] || continue
 builder_path="${builder_path:+$builder_path:}$bin"
done
PATH="${builder_path:?No absolute tool directories}" make -C "$ib" image PROFILE="$profile" PACKAGES="$(cat packages.txt)" FILES="$stage" DISABLED_SERVICES="cron ubihealthd bootcount gpio_switch smp_affinity" > "$work/build.log" 2>&1 || { tail -50 "$work/build.log";exit 1; }
dir="$ib/bin/targets/qualcommax/ipq60xx"
base="$dir/openwrt-qualcommax-ipq60xx-$profile"
diff -u packages.manifest "$base.manifest"
mkdir "$work/result"
cp "$ib"/build_dir/target-*/linux-qualcommax_ipq60xx/image-ipq6000-re-ss-01.dtb "$work/board.dtb"
cd "$work/result"
upgrade=03-RE-SS-01-sysupgrade-candidate.bin
cp "$base-squashfs-sysupgrade.bin" "$upgrade"
cp "$base.manifest" packages.manifest
cp "$work/access.txt" ACCESS-LOCAL.txt
cp "$repo/docs/first-boot.md" READ-ME.md
cp "$stage/usr/libexec/ax-report" ax-report.sh
images=("$upgrade")
if [[ "$target" == ram ]]; then
 images=(01-RE-SS-01-upstream-RAM.itb 02-RE-SS-01-AX-RAM-LAB.itb)
 cp "$src/$stock" "${images[0]}"
 "$repo"/scripts/ram.sh "$ib" "$work" "$PWD/${images[1]}"
fi
python3 -B "$repo/scripts/verify.py" "$ib" "$work" "$target"
sha256sum "${images[@]}" packages.manifest runtime.sha256 ax-report.sh READ-ME.md > SHA256SUMS
# Publish only the selected target. The RAM build's intermediate sysupgrade
# contains lab credentials and must remain in the disposable work directory.
mkdir -p "$(dirname "$out")"
mkdir -m 700 "$out"
install -m 600 "${images[@]}" ACCESS-LOCAL.txt "$out/"
cp -p packages.manifest runtime.sha256 ax-report.sh READ-ME.md SHA256SUMS "$out/"
cat SHA256SUMS
