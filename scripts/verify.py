"""Reject a mismatched target, truncated kernel, missing services or missing RAM payload."""
import hashlib
import json
import re
import shutil
import subprocess
import sys
import tarfile
from pathlib import Path

from overlay import overlay_paths, verify_overlay

if not __debug__:
    raise SystemExit("Firmware checks require Python assertions")

ib, work = map(Path, sys.argv[1:3])
target = sys.argv[3]
assert target in ("upgrade", "ram")
tools = ib / "staging_dir/host/bin"


def check_payload(paths):
    # BusyBox provides a legitimate /usr/bin/test. Check project test tools,
    # source files and test directories, including paths outside /usr.
    for name in paths:
        path = Path(name)
        if ("tests" in path.parts or "__pycache__" in path.parts or
                path.name in {"labcheck", "drive-power.sh", "radio-control.sh", "tproxy_udp.py"} or
                path.name.endswith((".test", ".go", ".cjs", ".pyc"))):
            raise SystemExit(f"Test artifact in firmware: {path}")


config = next(ib.glob("build_dir/target-*/linux-qualcommax_ipq60xx/linux-6.18.68/.config")).read_text().splitlines()
assert "CONFIG_BLK_DEV_INITRD=y" in config and "CONFIG_RD_ZSTD=y" in config
for flag in ("CGROUPS", "MEMCG", "CGROUP_WRITEBACK", "BLK_CGROUP", "BLK_DEV_THROTTLING",
             "CPU_FREQ_DEFAULT_GOV_SCHEDUTIL", "QCOM_WDT", "QCOM_TSENS", "DEFAULT_FQ_CODEL",
             "IP_MULTIPLE_TABLES", "MMC_BLOCK", "MMC_SDHCI_MSM", "QCOM_Q6V5_WCSS_SEC", "QCOM_MDT_LOADER"):
    assert f"CONFIG_{flag}=y" in config, flag
assert "CONFIG_NFT_TPROXY=m" in config and "CONFIG_NF_TPROXY_IPV4=m" in config
fw = next(Path.cwd().glob("03-*.bin"))
meta = work / "metadata.json"
subprocess.run([tools / "fwtool", "-i", meta, fw], check=True)
metadata = json.loads(meta.read_bytes())
assert metadata["supported_devices"] == ["jdcloud,re-ss-01"]
assert metadata["version"]["revision"] == "r39874-1a0bec5ae6"
base = "sysupgrade-jdcloud_re-ss-01/"
with tarfile.open(fw) as tar:
    kernel = tar.extractfile(base+"kernel").read()
    assert 0 < len(kernel) <= 6144*1024 and hashlib.sha256(kernel).hexdigest() == "b050d41640180c056563b0b6c125bcf594c38ae88055cb1f3dbe6a61d1678ce8"
    squash = work / "rootfs.squashfs"
    squash.write_bytes(tar.extractfile(base+"root").read())
root = work / "inspect"
check_payload(subprocess.check_output([tools/"unsquashfs4", "-l", squash], text=True).splitlines())
subprocess.run([tools/"unsquashfs4", "-no-progress", "-d", root, squash,"bin","sbin","etc","usr","lib","www"], check=True)
runtime = verify_overlay(work/"files", root)
for path in ["etc/rc.d/S18axgate", "etc/rc.d/S95axwifi", "etc/rc.d/S96axdata", "etc/rc.d/S98sysntpd",
             "etc/uci-defaults/99-ax", "usr/bin/mihomo", "usr/libexec/axctl",
             "etc/rc.d/S99axclock","etc/init.d/axdrive","usr/share/axgate/drive.html","usr/libexec/ax-report","usr/libexec/ax-ap",
             "usr/libexec/ax-first", "usr/share/axgate/cn-geosite.mrs", "usr/share/axgate/cn-geoip.mrs", "usr/share/axgate/lan.nft", "www/luci-static/resources/view/axgate.js",
             "usr/share/ucode/luci/controller/admin/axgate.uc", "usr/share/luci/menu.d/axgate.json",
             "usr/share/luci/menu.d/zz-ax-order.json", "etc/ax-first"]:
    assert (root/path).is_file(), path
for path in ["usr/bin/mihomo", "usr/libexec/axctl", "bin/ubus"]:
    assert (root/path).read_bytes()[18:20] == b"\xb7\x00"
    assert (root/path).stat().st_mode & 0o111
for path in ("usr/libexec/axctl", "usr/bin/mihomo"):
    binary = (root/path).read_bytes()
    for marker in (b"testing.MainStart", b"AX_DRIVE_POWER_CASE", b"TEST_CDN_NS", b"AX1800 virtual LAN"):
        assert marker not in binary, (path, marker)
    del binary
for name, count in (("network", 1), ("wpad", 2), ("ustpd", 1)):
    init = (root/"etc/init.d"/name).read_text()
    assert init.count('procd_set_param limits core="0 0"') == count and 'core="unlimited"' not in init
assert (root/"usr/libexec/ax-run").stat().st_mode & 0o111
assert not (root/"usr/libexec/ax-mihomo").exists()
writeback = (root/"etc/sysctl.d/90-ax-writeback.conf").read_text().splitlines()
assert [s for s in writeback if s and not s.startswith("#")] == [
    "vm.dirty_background_ratio=3", "vm.dirty_ratio=8"]
defaults = (root/"etc/uci-defaults/99-ax").read_text().splitlines()
assert (root/"lib/upgrade/keep.d/axdata").read_text().splitlines() == ["/etc/axgate/", "/etc/axhosts/"]
assert "set system.@system[0].conloglevel='5'" in defaults
assert "set dhcp.@dnsmasq[0].quietdhcp='1'" in defaults
assert 'quietdhcp "--quiet-dhcp"' in (root/"etc/init.d/dnsmasq").read_text()
assert 'config_foreach quiet_radio wifi-device' in (root/"usr/libexec/ax-first").read_text()
assert 'config_foreach restrict_wan rule' in defaults
assert (root/"etc/uci-defaults/98-ax-fw4").stat().st_mode & 0o111
syn = Path("usr/share/nftables.d/chain-pre/syn_flood/20-axgate.nft")
assert (root/syn).read_bytes() == (work/"files"/syn).read_bytes()
assert not (root/"usr/share/nftables.d/table-pre/20-axgate.nft").exists()
template = (root/"usr/share/firewall4/templates/ruleset.uc").read_text()
assert (template.index("jump syn_flood") < template.index("chain syn_flood {") <
        template.index("fw4.includes('chain-prepend', 'syn_flood')") <
        template.index("add @syn_flood_rate { iifname limit rate"))
assert "set syn_flood_rate {" in template and "flags dynamic,timeout" in template
firewall = (root/"sbin/fw4").read_text()
assert "fallback()" in firewall and 'create chain inet fw4 forward' in firewall
assert "fw4 fallback: the ruleset failed to load" in firewall
assert (root/"etc/rc.d/S19firewall").is_file()
assert (root/"www/luci-static/resources/view/system/style.js").is_file()
style_acl = json.loads((root/"usr/share/rpcd/acl.d/luci-mod-system.json").read_bytes())["luci-mod-system-style"]
assert style_acl["write"]["uci"] == ["luci"]
for viewer in ("tools/views.js", "view/status/dmesg.js", "ui.js"):
    path = Path("www/luci-static/resources")/viewer
    assert (root/path).read_bytes() == (work/"files"/path).read_bytes()
    if viewer != "ui.js":
        script = (root/path).read_text(encoding="utf-8")
        assert "_('Refresh log')" in script and "poll.add(this.pollLog" not in script
theme = Path("www/luci-static/bootstrap/cascade.css")
assert (root/theme).read_bytes() == (work/"files"/theme).read_bytes()
for menu in ("luci-mod-network", "luci-mod-system", "axgate", "zz-ax-order"):
    path = Path("usr/share/luci/menu.d")/(menu+".json")
    assert (root/path).read_bytes() == (work/"files"/path).read_bytes()
for key, value in (("axlocal.type", "local"), ("axlocal.table", "180"), ("axmark.in", "lan"),
                   ("axmark.mark", "0x1800"), ("axmark.lookup", "180"), ("axmark.priority", "10180")):
    assert f"set network.{key}='{value}'" in defaults
for service, role in (("axgate", "proxy"), ("axdrive", "drive")):
    assert "/usr/libexec/ax-run " + role in (root/"etc/init.d"/service).read_text()
assert (root/"etc/rc.d/S20network").is_file()
assert (root/"etc/rc.d/S19wpad").is_file()
# On modified RE-SS-01 boards the rootfs partition can exceed the fstools
# F2FS threshold. Both the formatter and the early boot driver are required
# before preinit can restore a sysupgrade backup to a writable overlay.
for tool in ("mkfs.f2fs", "fsck.f2fs"):
    assert (root/"usr/sbin"/tool).stat().st_mode & 0o111
assert "f2fs" in (root/"etc/modules-boot.d/30-fs-f2fs").read_text().splitlines()
assert "CONFIG_F2FS_FS=m" in config
for module in ("cfg80211", "mac80211", "ath11k", "ath11k_ahb", "ext4", "f2fs"):
    assert (root/"lib/modules/6.18.68"/(module+".ko")).stat().st_size > 0
stage2 = (root/"lib/upgrade/do_stage2").read_text()
assert 'if platform_do_upgrade "$IMAGE"; then' in stage2 and "Upgrade failed or refused" in stage2
assert "default_do_upgrade" not in stage2
assert (root/"lib/upgrade/do_stage2").stat().st_mode & 0o111
assert (root/"lib/upgrade/emmc.sh").read_bytes() == (work/"base/lib/upgrade/emmc.sh").read_bytes()
assert '74)\n\t\t\tnotify_firmware_broken' in (root/"usr/libexec/validate_firmware_image").read_text()
assert not (root/"etc/axgate/current.json").exists()
assert not (root/"etc/axgate/feeds.json").exists()
assert not (root/"etc/axgate/subscription.json").exists()
assert not (root/"etc/axgate/exit-hint.json").exists()
assert not (root/"etc/axgate/wired-home").exists()
assert not (root/"etc/axhosts/active/block").exists()
page = root/"www/luci-static/resources/view/axgate.js"
assert (root/"www/cgi-bin/luci").stat().st_mode & 0o005 == 0o005
assert page.stat().st_mode & 0o004
ui = page.read_text(encoding="utf-8")
assert all(op in ui for op in ("feeds-save", "nodes-now", "nodes-save", "nodes-stop", "自动优选"))
assert "callLoad:" in (root/"www/luci-static/resources/uci.js").read_text()
clock = (root/"etc/init.d/axclock").read_text(encoding="utf-8")
assert "/usr/libexec/axctl clock" in clock and "procd_set_param respawn 60 15 3" in clock
assert (root/"etc/hotplug.d/ntp/25-dnsmasqsec").is_file()
for service in ("cron", "ubihealthd", "bootcount", "gpio_switch", "smp_affinity"):
    assert not list((root/"etc/rc.d").glob("S*" + service))
assert not list((root/"etc/rc.d").glob("S*axdrive"))
for hook in ("K12axclock", "K13axdrive", "K90umount"):
    assert (root/"etc/rc.d"/hook).samefile(root/"etc/init.d"/hook[3:])
assert "jdcloud,re-ss-01" in (root/"lib/upgrade/platform.sh").read_text()
accounts = dict(line.split(":")[:2] for line in (root/"etc/shadow").read_text().splitlines())
assert {"daemon", "network", "nobody", "ntp", "dnsmasq", "logd", "ubus"} <= set(accounts)
assert accounts["root"].startswith("$6$") and (root/"etc/shadow").stat().st_mode & 0o077 == 0
assert (root/"etc/ax-first").stat().st_mode & 0o077 == 0
card = Path("ACCESS-LOCAL.txt").read_text(encoding="utf-8").splitlines()
actual = subprocess.check_output(["openssl", "passwd", "-6", "-salt", accounts["root"].split("$")[2],
                                  "-stdin"], input=card[3].split()[-1]+"\n", text=True).strip()
if actual != accounts["root"] or (root/"etc/ax-first").read_text().split() != [card[5].split()[-1],card[6].split()[-1]]:
    raise SystemExit("Local access card mismatch")
assert "jdcloud,re-ss-01" in subprocess.check_output(["fdtget",work/"board.dtb","/","compatible"], text=True)
assert hashlib.sha256((work/"board.dtb").read_bytes()).hexdigest() == "2732814ebe18c51dbb3954193f429d57cc28e743debdf8beb55976c9022aa4c0"


def prop(node, name, kind="s", *, tree=work/"board.dtb"):
    return subprocess.check_output(["fdtget", "-t", kind, tree, node, name], text=True).strip()


wifi = "/soc@0/wifi@c000000"
wcss = "/soc@0/remoteproc@cd00000"
region = "/reserved-memory/memory@4ab00000"
assert prop(wifi, "status") == "okay" and prop(wifi, "qcom,ath11k-fw-memory-mode", "x") == "1"
assert prop(wifi, "qcom,rproc", "x") == prop(wcss, "phandle", "x")
assert prop(wcss, "memory-region", "x") == prop(region, "phandle", "x")
assert prop(region, "reg", "x") == "0 4ab00000 0 3700000"
variant = prop(wifi, "qcom,calibration-variant")
assert variant == "JDC-RE-SS-01"
fwdir = root/"lib/firmware"
assert ("variant="+variant).encode() in (fwdir/"ath11k/IPQ6018/hw1.0/board-2.bin").read_bytes()
assert not (fwdir/"ath11k/IPQ6018/hw1.0/cal-ahb-c000000.wifi.bin").exists()
names = prop(wcss, "firmware-name").split()
assert names == ["IPQ6018/q6_fw.mdt", "IPQ6018/m3_fw.mdt"]
for name in names:
    mdt = fwdir/name
    assert mdt.read_bytes()[:4] == b"\x7fELF"
    parts = mdt.with_suffix(".flist").read_text().splitlines()
    assert parts and all((mdt.parent/Path(part).name).stat().st_size > 0 for part in parts)
if target == "ram":
    fit = next(Path.cwd().glob("02-*.itb"))
    info = subprocess.check_output([tools/"mkimage","-l",fit], text=True)
    assert info.count("Hash algo:    sha256") == 3
    default = prop("/configurations", "default", tree=fit)
    assert default == "config@cp03-c2"
    for key, kind in (("kernel", "kernel"), ("fdt", "flat_dt"), ("ramdisk", "ramdisk")):
        name = prop("/configurations/" + default, key, tree=fit)
        assert name == key + "-1" and prop("/images/" + name, "type", tree=fit) == kind
    ram = subprocess.check_output(["zstd", "-dq", "-c", work/"ramdisk.cpio.zst"])
    assert (work/"ramdisk.cpio.zst").read_bytes() in fit.read_bytes()
    check_payload(subprocess.check_output(["cpio", "-it", "--quiet"], input=ram).decode().splitlines())
    for item in (b"init", b"usr/bin/mihomo", b"usr/libexec/axctl", b"usr/libexec/ax-run", b"etc/ax-first",
                 b"etc/rc.d/K13axdrive"):
        assert item+b"\0" in ram
    assert not re.search(rb"etc/rc\.d/S[0-9]{2}axdrive\0", ram)
    assert accounts["root"].encode() in ram
    extracted = work / "ram-inspect"
    extracted.mkdir()
    subprocess.run(["cpio", "-id", "--quiet", "--no-preserve-owner", "--no-absolute-filenames",
                    *sorted(overlay_paths() | {"etc/ax-first"})], cwd=extracted, input=ram, check=True)
    assert verify_overlay(work/"files", extracted) == runtime
else:
    assert not list(Path.cwd().glob("*.itb"))
tests = Path(__file__).resolve().parents[1]/"tests"
subprocess.run([sys.executable, tests/"board.py", root, tools/"fwtool", fw], cwd=work, check=True)
if (all(shutil.which(tool) for tool in ("qemu-aarch64-static", "nft", "chroot", "unshare", "flock")) and
        subprocess.run(["unshare", "-Urn", "true"], stderr=subprocess.DEVNULL).returncode == 0):
    subprocess.run([sys.executable, "-B", tests/"fw4_upgrade.py", root], cwd=work, check=True)
else:
    print("Skipping ARM64 firewall recovery test (needs static QEMU, nft, chroot, flock and namespaces)")
Path("runtime.sha256").write_text(runtime, encoding="ascii")
print(f"Verified RE-SS-01 {target} payload, kernel, squashfs, services and ARM64 executables.")
