#!/usr/bin/env bash
# Separate FIT ramdisk. This is an additional test path, not an eMMC or recovery image.
set -euo pipefail
ib="$1"; work="$2"; dest="$3"
kd=$(echo "$ib"/build_dir/target-*/linux-qualcommax_ipq60xx)
root=$(echo "$ib"/build_dir/target-*/root-qualcommax)
cd "$work"
cp "$ib/target/linux/generic/other-files/init" "$root/init"
chmod 755 "$root/init"
(
 cd "$root"
 find . -print0 | LC_ALL=C sort -z | cpio -o --null --format=newc --owner=0:0 --quiet
) | zstd -q -10 -T2 > ramdisk.cpio.zst
gzip -n -9 -c "$kd/Image" > Image.gz
cat > test.its <<'EOF'
/dts-v1/;
/ {
 description = "AX1800 Pro / RE-SS-01 RAM test";
 #address-cells = <1>;
 images {
  kernel-1 {
   description = "OpenWrt Linux 6.18.68";
   data = /incbin/("Image.gz");
   type = "kernel"; arch = "arm64"; os = "linux"; compression = "gzip";
   load = <0x41000000>; entry = <0x41000000>;
   hash-1 { algo = "crc32"; }; hash-2 { algo = "sha256"; };
  };
  fdt-1 {
   description = "OpenWrt jdcloud_re-ss-01";
   data = /incbin/("board.dtb");
   type = "flat_dt"; arch = "arm64"; compression = "none";
   hash-1 { algo = "crc32"; }; hash-2 { algo = "sha256"; };
  };
  ramdisk-1 {
   description = "ax1800Pro OpenWrt test cpio";
   data = /incbin/("ramdisk.cpio.zst");
   type = "ramdisk"; arch = "arm64"; os = "linux"; compression = "none";
   hash-1 { algo = "crc32"; }; hash-2 { algo = "sha256"; };
  };
 };
 configurations {
  default = "config@cp03-c2";
  config@cp03-c2 {
   description = "OpenWrt jdcloud_re-ss-01 RAM";
   kernel = "kernel-1"; fdt = "fdt-1"; ramdisk = "ramdisk-1";
  };
 };
};
EOF
"$ib/staging_dir/host/bin/mkimage" -f test.its "$dest"
