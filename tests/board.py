"""Exercise the actual image hooks against a temporary, file-only GPT fixture."""
import io
import shutil
import struct
import subprocess
import sys
import tarfile
from pathlib import Path
from tempfile import TemporaryDirectory


root, fwtool, image = (Path(arg).resolve(strict=True) for arg in sys.argv[1:])


def source(name):
    # Load only the pure shell helpers, never the eMMC writer or reboot code.
    return "\n".join(line for line in (root/name).read_text().splitlines()
                     if not line.startswith(". /lib/")) + "\n"


def run(script, status=0):
    result = subprocess.run(["bash", "-c", fixture + script], cwd=tmp, capture_output=True, text=True)
    assert result.returncode == status, (script, result.returncode, result.stdout, result.stderr)
    return result.stdout.strip()


def part(num, name, start, size, disk=0):
    dev = f"mmcblk{disk}p{num}"
    p = tmp/"sys"/dev
    p.mkdir(exist_ok=True)
    (p/"uevent").write_text(f"PARTNAME={name}\n")
    (p/"start").write_text(f"{start}\n")
    (p/"size").write_text(f"{size}\n")
    (tmp/dev).touch()
    return tmp/dev


def check(slot, ok=True):
    cfg.write_bytes(slot)
    if ok:
        return run('platform_check_image real.bin && echo "$EMMC_KERN_DEV $EMMC_ROOT_DEV"')
    run("platform_check_image real.bin", 74)


def check_stage2(expected):
    # Only exercise the decision block. No imports, actual writer or reboot.
    stage = (root/"lib/upgrade/do_stage2").read_text()
    start = stage.index('if platform_do_upgrade "$IMAGE"; then')
    end = stage.index("\nsleep 1\n", start)
    block = stage[start:end]
    assert not any(word in block.replace("/dev/null", "") for word in ("reboot", "umount", "include", "/dev/", "dd "))
    script = """
v() { echo "$*"; }
emmc_do_upgrade() { echo "writer $EMMC_KERN_DEV $EMMC_ROOT_DEV"; }
emmc_copy_config() { echo backup; }
IMAGE=real.bin
UPGRADE_BACKUP=backup
"""
    (tmp/"backup").write_bytes(b"test")
    assert run(script + block).splitlines() == expected


def malformed(names, kernel_size=40, used=512):
    kernel = struct.pack(">II", 0xd00dfeed, kernel_size).ljust(40, b"\0")
    rootfs = struct.pack("<4s24xI8xQ", b"hsqs", 4, used).ljust(512, b"\0")
    with tarfile.open(tmp/"bad.bin", "w", format=tarfile.USTAR_FORMAT) as archive:
        for name in ["", "CONTROL", *names]:
            data = {"": b"", "CONTROL": b"board", "kernel": kernel, "root": rootfs}[name]
            header = tarfile.TarInfo("sysupgrade-jdcloud_re-ss-01/" + name)
            header.size = len(data)
            if not name:
                header.type = tarfile.DIRTYPE
            archive.addfile(header, io.BytesIO(data))
    subprocess.run([fwtool, "-I", "-", tmp/"bad.bin"], input=b"{}", check=True)
    run("platform_check_image bad.bin", 74)


with TemporaryDirectory() as td:
    tmp = Path(td)
    (tmp/"sys").mkdir()
    shutil.copyfile(image, tmp/"real.bin")
    fixture = 'board_name() { echo jdcloud,re-ss-01; }\n' + f'fwtool() {{ "{fwtool}" "$@"; }}\n'
    fixture += source("lib/functions/bootconfig.sh") + source("lib/functions/caldata.sh")
    fixture += source("lib/functions/ax-mmc.sh").replace("-b ", "-f ").replace("/dev/$dev", "./$dev")
    fixture += source("lib/upgrade/platform.sh")
    fixture = fixture.replace("/sys/class/block/", "./sys/")
    cfg = part(1, "0:BOOTCONFIG", 2048, 2048)
    art = part(2, "0:ART", 4096, 2048)
    part(3, "0:HLOS", 6144, 12288)
    part(4, "rootfs", 18432, 131072)
    part(5, "0:HLOS_1", 149504, 12288)
    part(6, "rootfs_1", 161792, 131072)

    cal = 'FIRMWARE=ath11k/IPQ6018/hw1.0/cal-ahb-c000000.wifi.bin\n'
    cal += source("etc/hotplug.d/firmware/11-ath11k-caldata").replace("/lib/firmware/$FIRMWARE", "cal.bin")
    payload = bytes(range(256)) * 256
    for bad in (b"", payload[:4096], bytes(65536), b"\xff" * 65536):
        art.write_bytes(bytes(4096) + bad)
        run(cal, 1)
        assert not list(tmp.glob("cal.bin*"))
    art.write_bytes(bytes(4096) + payload)
    run(cal)
    art.write_bytes(b"")
    run(cal)
    assert (tmp/"cal.bin").read_bytes() == payload

    boot = bytearray(336)
    boot[:4], boot[332:] = bytes.fromhex("a0a1a2a3"), bytes.fromhex("b0b1b2b3")
    boot[8], boot[132:138] = 7, b"rootfs"
    assert check(boot) == "./mmcblk0p3 ./mmcblk0p4"
    check_stage2(["writer ./mmcblk0p3 ./mmcblk0p4", "backup", "Upgrade completed"])
    boot[0], boot[148] = 0xa1, 1
    assert check(boot) == "./mmcblk0p5 ./mmcblk0p6"
    check(boot[:148], False)
    for offset, value in [(0, 0), (332, 0), (8, 6), (8, 17), (132, 0), (148, 2), (149, 1)]:
        damaged = boot.copy()
        damaged[offset] = value
        check(damaged, False)
    cfg.write_bytes(boot)
    run('board_name() { echo unknown; }; platform_check_image real.bin', 74)
    run("UPGRADE_BACKUP=missing platform_check_image real.bin", 74)
    with (tmp/"oversize").open("wb") as backup:
        backup.truncate(64 * 1024 * 1024)
    run("UPGRADE_BACKUP=oversize platform_check_image real.bin", 74)
    malformed(["kernel"])
    malformed(["kernel", "root", "root"])
    malformed(["kernel", "root"], kernel_size=41)
    malformed(["kernel", "root"], used=513)
    malformed(["kernel", "root"], used=2**32 + 512)
    part(2, "0:ART", 4096, 135)
    check(boot, False)
    part(2, "0:ART", 4096, 2048)
    part(5, "0:HLOS_1", 149504, 4096)
    check(boot, False)
    part(5, "0:HLOS_1", 149504, 12288)
    part(6, "rootfs_1", 161792, 49152)
    check(boot, False)
    part(6, "rootfs_1", 161791, 131072)
    check(boot, False)
    part(6, "missing", 161792, 131072)
    check(boot, False)
    part(6, "rootfs_1", 161792, 131072, disk=1)
    check(boot, False)
    part(6, "rootfs_1", 161792, 131072)
    check(boot, False)
    run('emmc_do_upgrade() { exit 99; }; platform_do_upgrade real.bin', 74)
    check_stage2(["Upgrade failed or refused. Skipping configuration copy."])
    print("Verified calibration staging, both slots and rejected layout/archive fixtures.")
