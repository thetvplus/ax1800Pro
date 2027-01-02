# ax1800Pro

OpenWrt firmware for the JD Cloud AX1800 Pro (`RE-SS-01`).

[简体中文](README.md) · [User guide](docs/guide.en.md) · [Build](docs/build.en.md) · [Test results (Chinese)](docs/review.md)

Ethernet takes priority. Unplug the WAN cable to fall back to a configured Wi-Fi uplink. On unfamiliar networks, the firewall restricts access to the upstream LAN. You can grant one device up to 10 minutes to sign in to a captive portal.

- **Transparent proxy** — Mihomo handles TCP and UDP from LAN clients to public IPv4 addresses. Mainland China traffic goes direct by default. Pin a node to disable probes. With multiple nodes, failover requires two failed checks against different sites and a working backup.
- **Hosts** — Merge custom domains, local files and HTTPS feeds into one deduplicated list. No blocklist is bundled.
- **File server** — Uses a separate partition and account. Off by default.

## Images

Source only. Tested on one modified unit. Check the [bootloader, eMMC layout and recovery options](docs/first-boot.en.md) before flashing.

- `ram` builds two temporary boot images, upstream `01` and custom `02`.
- `upgrade` builds `03` for `sysupgrade` on compatible partition layouts only. **Never flash it from the stock UI or U-Boot.**

After a clean install of a custom image, connect over LAN and open [192.168.2.1](https://192.168.2.1/). Verify the certificate, then sign in as `root` with the password in the matching `ACCESS-LOCAL.txt`. Upgrades that keep settings retain your address and password.

[axctl](cmd/axctl/) · [LuCI](files/www/luci-static/resources/view/axgate.js) · [Mihomo patch](scripts/mihomo.patch) · [Tests](tests/) · [Documentation](docs/README.md)
