"""Check the extracted fw4, ARM64 UCI defaults and recovery in an isolated netns."""
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess as sp
import sys
import tempfile

# No service, login or network configuration from the real device is used.
# Bind zones directly to the test interfaces since there is no netifd/ubus.
LEGACY = """
config defaults
 option syn_flood '1'
 option input 'REJECT'
 option output 'ACCEPT'
 option forward 'REJECT'
config zone
 option name 'lan'
 list device 'br-lan'
 option input 'ACCEPT'
 option forward 'ACCEPT'
 option output 'ACCEPT'
config zone
 option name 'wan'
 list device 'wan'
 option input 'REJECT'
 option forward 'DROP'
 option output 'ACCEPT'
config forwarding
 option src 'lan'
 option dest 'wan'
config rule
 option name 'Allow-IGMP'
 option src 'wan'
 option proto 'igmp'
 option family 'ipv4'
 option target 'ACCEPT'
"""
for direction in ("Input", "Forward"):
    kinds = "echo-request echo-reply destination-unreachable packet-too-big time-exceeded bad-header unknown-header-type"
    if direction == "Input":
        kinds += " router-solicitation neighbour-solicitation router-advertisement neighbour-advertisement"
    LEGACY += f"""
config rule
 option name 'Allow-ICMPv6-{direction}'
 option src 'wan'
 option proto 'icmp'
 option limit '1000/sec'
 option family 'ipv6'
 option target 'ACCEPT'
"""
    if direction == "Forward":
        LEGACY += " option dest '*'\n"
    LEGACY += "".join(f" list icmp_type '{name}'\n" for name in kinds.split())
LEGACY += """
config redirect 'axdns'
 option name 'LAN DNS'
 option proto 'tcp udp'
 option src 'lan'
 option src_dport '53'
 option dest_port '53'
 option family 'ipv4'
 option target 'DNAT'
"""

# Run the actual init fragment and fw4 shell logic under bash. Only redirect
# the interpreter, volatile files and include paths to the disposable tree.
WRAPPERS = """
uci() { chroot "$LAB" /qemu /sbin/uci "$@"; }
ucode() { chroot "$LAB" /qemu /usr/bin/ucode "$@"; }
utpl() {
 chroot "$LAB" /qemu /usr/bin/utpl "$@" |
  sed "s|/usr/share/nftables.d/|$LAB/usr/share/nftables.d/|g;s|/etc/nftables.d/|$LAB/etc/nftables.d/|g"
}
logger() { cat >/dev/null; }
"""


def check(image, lab):
    if socket.if_nameindex() != [(1, "lo")] or sp.check_output(["nft", "list", "ruleset"]):
        raise RuntimeError("expected an empty test network")
    for name in ("lib", "usr/lib", "usr/share/ucode", "usr/share/firewall4", "usr/share/nftables.d"):
        shutil.copytree(image/name, lab/name, symlinks=True)
    for name in ("usr/bin/ucode", "usr/bin/utpl", "sbin/uci", "etc/config/firewall"):
        (lab/name).parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(image/name, lab/name, follow_symlinks=False)
    shutil.copy2(shutil.which("qemu-aarch64-static"), lab/"qemu")
    for name in ("tmp/.uci", "var/run", "etc/nftables.d", "dev", "proc", "rom/etc/config"):
        (lab/name).mkdir(parents=True, exist_ok=True)
    (lab/"proc/version").write_text("Linux version 6.18.68\n")
    network = lab/"etc/config/network"
    network.write_text("config rule 'axmark'\nconfig route 'axlocal'\n")
    config = lab/"etc/config/firewall"
    shutil.copy2(config, lab/"rom/etc/config/firewall")
    upgrade = (image/"etc/uci-defaults/98-ax-fw4").read_text().replace("[ -r /rom/", '[ -r "$LAB"/rom/')
    fw4 = (image/"sbin/fw4").read_text().replace("=/var/run/", '="$LAB"/var/run/')

    def shell(script, *args, fail=False):
        result = sp.run(["bash", "-c", WRAPPERS + script, "test", *args], env=dict(os.environ, LAB=str(lab)),
                        stdin=sp.DEVNULL, text=True, capture_output=True)
        if result.returncode != int(fail):
            raise RuntimeError(f"unexpected status {result.returncode} {args}: {result.stderr}")
        return result.stdout

    def rules():
        return json.loads(shell("ucode -e 'let c=require(\"uci\").cursor(), a=[]; "
                                "c.foreach(\"firewall\", \"rule\", r => { push(a, r); }); print(a);'"))

    for fixture in [config.read_text(), LEGACY.replace("option src 'wan'", "option src 'private'"),
                    LEGACY.replace("option target 'ACCEPT'", "option target 'ACCEPT'\n option enabled '0'"),
                    LEGACY + LEGACY[LEGACY.index("config rule\n"):LEGACY.index("config redirect")]]:
        config.write_text(fixture)
        shell(upgrade)
        assert not shell("uci changes firewall"), "modified non-default or duplicate rules"

    config.write_text(LEGACY.replace("option limit '1000/sec'", "option limit '50/sec'", 1))
    shell(upgrade)
    modified = rules()
    assert len(modified) == 3 and modified[1]["limit"] == "50/sec"
    assert modified[0]["dest_ip"] == "224.0.0.0/4"
    shell("uci revert firewall")

    config.write_text(LEGACY)
    shell(upgrade)
    shell("uci commit firewall")
    migrated = rules()
    assert [r["name"] for r in migrated] == [
        "Allow-IGMP", "Allow-ICMPv6-Input", "Drop-ICMPv6-Ping-Input", "Allow-ICMPv6-ND",
        "Allow-ICMPv6-RA", "Allow-ICMPv6-Forward", "Drop-ICMPv6-Ping-Forward"]
    assert migrated[0]["dest_ip"] == "224.0.0.0/4" and migrated[4]["src_ip"] == "fe80::/10"
    assert migrated[5]["icmp_type"] == ["echo-request"]
    assert shell("uci get firewall.axdns.dest_port").strip() == "53"
    shell(upgrade)
    assert not shell("uci changes firewall"), "second migration was not a no-op"

    def table():
        return sp.check_output(["nft", "-s", "list", "table", "inet", "fw4"], text=True)

    broken = lab/"etc/nftables.d/invalid.nft"
    broken.write_text("intentionally invalid test input\n")
    shell(fw4, "start", fail=True)
    fallback = table()
    assert "fw4 fallback:" in fallback and "hook forward priority filter; policy drop;" in fallback
    assert 'iifname "br-lan" accept' in fallback and 'iifname "wan" drop' in fallback
    broken.unlink()
    shell(fw4, "reload")
    good = table()
    assert "fw4 fallback:" not in good and "Allow-IGMP" in good and "LAN DNS" in good
    assert good.index("limit rate 100/second") < good.index("add @syn_flood_rate")
    broken.write_text("intentionally invalid test input\n")
    shell(fw4, "reload", fail=True)
    assert table() == good, "working firewall changed on failed reload"
    broken.unlink()
    shell("uci set firewall.@defaults[0].syn_flood=0")
    shell(fw4, "reload")
    # nft flush table can retain an empty chain and set. No hook or
    # effective limit should survive turning off SYN protection.
    disabled = table()
    assert "jump syn_flood" not in disabled and "add @syn_flood_rate" not in disabled
    assert "limit rate 100/second" not in disabled and "LAN DNS" in disabled
    shell("uci revert firewall")
    shell(fw4, "reload")
    assert table() == good, "restoring protection changed other rules"
    fresh = (image/"etc/uci-defaults/99-ax").read_text().splitlines()
    zone = [s for s in fresh if s.startswith(("set firewall.ax_", "add_list firewall.ax_"))]
    assert len(zone) >= 25
    shell("uci -q batch <<'EOF'\n" + "\n".join(zone) + "\nEOF")
    shell("uci delete firewall.ax_private.mark; uci set firewall.ax_private.enabled=0; uci commit firewall")
    shell(upgrade)
    assert not shell("uci changes firewall")
    shell("uci delete firewall.ax_private.enabled; uci commit firewall")
    shell(upgrade)
    assert shell("uci get firewall.ax_private.mark").strip() == "!0x18a1"
    shell("uci commit firewall")
    shell(upgrade)
    assert not shell("uci changes firewall")
    shell(fw4, "reload")
    line = next(x for x in table().splitlines() if "AX-WWAN-private" in x)
    assert "mark != 0x000018a1 " in line and "jump reject_to_axpublic" in line, line
    print("Verified ARM64 defaults, custom rules, fw4 fallback, reload and recovery.")


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Tests require assertions")
    if len(sys.argv) == 2:
        sp.run(["unshare", "-Urn", sys.executable, "-B", __file__, sys.argv[1],
                str(os.stat("/proc/self/ns/net").st_ino)], check=True)
    elif len(sys.argv) == 3 and int(sys.argv[2]) != os.stat("/proc/self/ns/net").st_ino:
        with tempfile.TemporaryDirectory() as tmp:
            check(Path(sys.argv[1]), Path(tmp))
    else:
        raise SystemExit("Usage: fw4_upgrade.py <unpacked AX1800Pro image>")
