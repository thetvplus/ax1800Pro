"""Populate the locked cache. Never accept a different build of a moving snapshot."""
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import hashlib
import os
import tempfile
import urllib.request

REPO = Path(__file__).resolve().parents[1]
CACHE = Path(os.environ.get("AX_CACHE", REPO / "cache"))
TARGET = "https://downloads.openwrt.org/snapshots/targets/qualcommax/ipq60xx/"
PACKAGES = "https://downloads.openwrt.org/snapshots/packages/aarch64_cortex-a53/"
ABI = "6.18.68-1-2e84e0ef2e2da0e8bf3e4f067f9530c6"
RULES = "c3dbd7350b5bb4ec507cd13aa0e1d6f0811014e4"


def origin(name):
    file = Path(name).name
    if name.startswith("openwrt-"):
        return TARGET + file
    if name == "mihomo-v1.19.36.zip":
        return "https://proxy.golang.org/github.com/metacubex/mihomo/@v/v1.19.36.zip"
    if name in ("cn-geosite.mrs", "cn-geoip.mrs"):
        kind = file[3:-4]
        return f"https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/{RULES}/geo/{kind}/cn.mrs"
    if not name.startswith("apk/"):
        raise ValueError(name)
    if file.startswith("kmod-"):
        return TARGET + "kmods/" + ABI + "/" + file
    if file.startswith(("dropbear-", "fstools-", "fwtool-", "ipq-wifi-", "libgcc1-", "libpthread-",
                        "librt-", "mtd-", "procd-ujail-", "ubi-utils-", "uboot-envtools-")):
        return TARGET + "packages/" + file
    if file.startswith(("liblucihttp", "luci-", "rpcd-mod-luci-", "rpcd-mod-rrdns-", "ucode-mod-html-")):
        return PACKAGES + "luci/" + file
    if file.startswith("cgi-io-"):
        return PACKAGES + "packages/" + file
    return PACKAGES + "base/" + file


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def acquire(line):
    expected, name = line.split()
    url = origin(name)
    path = CACHE / name
    if path.is_file():
        if digest(path) != expected:
            raise ValueError(f"Local hash mismatch, leaving unchanged: {path}")
        return
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=path.parent) as tmp:
        candidate = Path(tmp) / "download"
        with urllib.request.urlopen(url, timeout=60) as src, candidate.open("wb") as out:
            if not src.geturl().startswith("https://"):
                raise ValueError("HTTPS required")
            while block := src.read(1024 * 1024):
                out.write(block)
                if out.tell() > 128 << 20:
                    raise ValueError(f"Oversize download: {url}")
        if digest(candidate) != expected:
            raise ValueError(f"Snapshot changed, restore matching cache: {url}")
        candidate.replace(path)


if __name__ == "__main__":
    locked = (REPO / "sources.sha256").read_text(encoding="utf-8").splitlines()
    acquire(locked[0])  # Refuse a rotated ImageBuilder before requesting packages.
    with ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(acquire, locked[1:]))
    print(f"Verified {len(locked)} inputs.")
