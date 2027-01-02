# Before you install on the RE-SS-01

[简体中文](first-boot.md) · [English home](../README.en.md) · [Documentation](README.md)

> [!WARNING]
> Hardware testing covers one modified JD Cloud AX1800 Pro. It used a separate installation package for a 6 MiB kernel layout. An earlier direct upgrade lost management access. The source tree does not provide a universal factory installer. Do not force an upgrade or use the stock UI, iStoreOS or an unverified bootloader to flash these images.

## Identify the hardware

1. On the current system, check the board ID, bootloader, detected RAM, eMMC partition names, offsets and sizes, active slot and radio calibration partition. Establish a recovery method for this specific unit before writing anything.
2. Keep the original configuration and recovery data offline. Back up files on the data volume separately. Never publish credentials, serial numbers or subscriptions.
3. Where administrative access is available, the bundled `ax-report.sh` reads board, memory, partition and health information. The report does not contact the internet or write partitions. The rootfs selector alone cannot establish which slot booted.
4. Verify both radios, signal quality, reconnection, each LAN port and detected RAM in a compatible temporary environment first. The 1 GiB figure in the [test results](review.md) refers to modified RAM. Check what your own bootloader and Linux detect.

## Choose the right image

| Image | Use | Credentials |
| --- | --- | --- |
| `01` | Upstream OpenWrt RAM image. Test only if the bootloader supports it. Use an isolated Ethernet connection. | Upstream defaults |
| `02` | Custom RAM image with a separate FIT ramdisk. Verify load addresses, ramdisk support and hash support first. | `ram/ACCESS-LOCAL.txt` from this build |
| `03` | Sysupgrade candidate for a compatible eMMC layout. Never upload to a U-Boot recovery page or write it as a raw partition or disk image. | `upgrade/ACCESS-LOCAL.txt` for a clean install. Retained settings keep the existing credentials. |

RAM sessions lose their trial settings on restart. An installed system boots independently of `01` and `02`. See the [build guide](build.en.md) for output paths and checksums.

## Upgrade and recovery

- Verify `SHA256SUMS` from the same build. The running firmware controls upgrade validation. This project's [layout checks](../files/lib/upgrade/platform.sh) only apply when upgrading from a system that already includes them. Check `0:BOOTCONFIG`, `0:ART` and the matching `0:HLOS` and `rootfs` slots, including `_1` variants. Stop if the layout differs or recovery is uncertain.
- For a compatible upgrade that preserves settings, inspect `sysupgrade -l` for network settings, SSH host keys, certificates, `/etc/axgate/` and `/etc/axhosts/`. Older builds may preserve fewer files. Keep power connected throughout the upgrade and recovery process.
- Start on isolated LAN. Check `df -h /overlay` and `cat /proc/mounts` before saving settings. If the writable layer exists only in RAM, stop and investigate.
- Run `fw4 check` and inspect `nft list chain inet fw4 forward`. If you see `!fw4 fallback`, forwarding is paused. Correct the configuration over LAN and run `fw4 check` again before `fw4 reload`. Recheck forwarding and DNS. Review custom firewall rules separately.

## First sign-in

1. Connect one computer to LAN. For a fresh custom image, open [192.168.2.1](https://192.168.2.1/). The router generates a TLS certificate on first boot. Verify its fingerprint over a trusted connection before signing in. After a settings-preserving upgrade, use the previous address.
2. Sign in as `root`. On the matching card, **管理密码** is the admin password and **AP 密钥** is the hotspot key. Change both after setup. Keep the card and custom image private.
3. To switch from Simplified Chinese, open **系统 → 语言和界面**, select **English**, then click **保存并应用**. Configure an uplink from **Home**. Connect a LAN cable when applying network changes and confirm within the displayed countdown. Allow rollback if the new address is unreachable.
4. Verify the default route, DNS and system time before enabling scheduled services. Check client connectivity first, then add [proxying, filtering or storage](guide.en.md) one service at a time. Avoid restoring a full backup from another device.

With the default layout, `/usr/libexec/ax-report` should show `LAN rules=1 local routes=1`. When proxying is active, check the TCP and UDP listeners for both DNS and TProxy. Verify the exit from a client as well. A listening socket alone cannot confirm reachability.

## Storage prerequisites

Back up and identify a separate, healthy eMMC ext4 data partition. Keep it separate from the root filesystem, overlay and both firmware slots. A partition label alone is insufficient.

- An unbound volume mounted manually at `/mnt/axdata` must have a recognized partition name (`axdata`, `userdata`, `data` or `storage`) and the mount options `rw,nodev,nosuid,noexec`.
- The optional first binding command `/usr/libexec/axctl bind-drive` is specific to a verified 64 GB layout. It requires `mmcblk0p24` named `primary`, starting at sector `4810752` with `114972637` sectors of 512 bytes each. The existing ext4 volume must be healthy, unmounted and free of an old `AX-Cloud` directory. Do not change a partition table to satisfy these checks.
- Binding records the partition and filesystem identities in `/etc/axgate/volume.json`. Startup verifies the binding before mounting. It does not format a volume. Enable [local storage](guide.en.md#local-storage) separately and test with disposable files. Keep the admin and storage ports off WAN.
