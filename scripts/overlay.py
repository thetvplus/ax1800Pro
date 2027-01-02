"""Check the project overlay and list only files that persist after first boot."""
import hashlib
from pathlib import Path


def overlay_paths():
    inputs = Path(__file__).with_name("firmware.files").read_text().splitlines()
    paths = {name.removeprefix("files/") for name in inputs if name.startswith("files/")}
    # Generated from the pinned packages and source during the build.
    return paths | {
        "etc/init.d/network", "etc/init.d/ustpd", "etc/init.d/wpad",
        "lib/upgrade/do_stage2", "usr/bin/mihomo", "usr/libexec/axctl",
        "usr/lib/lua/luci/i18n/axgate.zh-cn.lmo",
        "usr/share/axgate/cn-geoip.mrs", "usr/share/axgate/cn-geosite.mrs",
        "usr/share/luci/menu.d/luci-mod-network.json", "usr/share/luci/menu.d/luci-mod-system.json",
        "www/luci-static/bootstrap/cascade.css", "www/luci-static/resources/tools/views.js",
        "www/luci-static/resources/ui.js", "www/luci-static/resources/view/status/dmesg.js",
    }


def digest(root, name):
    path = root / name
    if not path.is_file() or path.resolve() != root.resolve() / name:
        raise ValueError(f"Missing or indirect overlay file: {name}")
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def verify_overlay(stage, image):
    paths = overlay_paths()
    actual = {p.relative_to(stage).as_posix() for p in stage.rglob("*") if p.is_symlink() or not p.is_dir()}
    # The builder adds service accounts to shadow. It and ax-first contain
    # per-image credentials and must not contribute to the public file list.
    if actual != paths | {"etc/ax-first", "etc/shadow"}:
        raise ValueError("Unexpected firmware staging contents")
    lines = []
    for name in sorted(paths | {"etc/ax-first"}):
        expected = digest(stage, name)
        if digest(image, name) != expected:
            raise ValueError(f"Firmware file differs from staging: {name}")
        if name != "etc/ax-first" and not name.startswith("etc/uci-defaults/"):
            lines.append(f"{expected}  /{name}\n")
    return "".join(lines)
