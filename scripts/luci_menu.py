"""Build the navigation overrides against the exact LuCI packages in the image."""
import hashlib
import json
from pathlib import Path
import struct
import sys


# LuCI uses the English label as the lookup key, including in the server-side menu.
LABELS = {
    "Home": "首页",
    "Transparent proxy and routing": "透明代理与分流",
    "Hosts filtering": "Hosts 过滤",
    "Schedules": "定时开关",
    "Connections and interfaces": "连接与接口",
    "Access settings": "访问设置",
    "Device settings": "设备设置",
    "Device information": "设备信息",
    "Real-time traffic": "实时流量",
    "Network diagnostics": "网络诊断",
    "Refresh log": "刷新日志"
}


def message_id(label):
    # LuCI's SuperFastHash for our ASCII msgids, matching cbi.js and luci.core.
    b = label.encode("ascii")
    mask = 0xffffffff
    value = len(b)
    while len(b) >= 4:
        first, second = struct.unpack_from("<HH", b)
        value += first
        value = ((value << 16) ^ (second << 11) ^ value) & mask
        value += value >> 11
        b = b[4:]
    if b:
        value += int.from_bytes(b[:2], "little")
        left, right = ((10, 1), (11, 17), (16, 11))[len(b)-1]
        value = (value ^ (value << left) ^ ((b[2] << 18) if len(b) == 3 else 0)) & mask
        value += value >> right
    for left, right in ((3, 5), (4, 17), (25, 6)):
        value = (value ^ (value << left)) & mask
        value += value >> right
    return value & mask


def catalog(dest):
    # A singular-string LMO consists of padded text, a sorted index and its offset.
    body = bytearray()
    entries = {}
    for key, label in LABELS.items():
        data = label.encode("utf-8")
        ident = message_id(key)
        if ident in entries:
            raise ValueError(f"Duplicate LuCI string ID for {key}")
        entries[ident] = struct.pack(">IIII", ident, 1, len(body), len(data))
        body.extend(data.ljust((len(data) + 3) & ~3, b"\0"))
    index = b"".join(entries[i] for i in sorted(entries))
    path = dest / "usr/lib/lua/luci/i18n/axgate.zh-cn.lmo"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(body + index + struct.pack(">I", len(body)))


def prepare(src, dest):
    catalog(dest)
    folder = Path("usr/share/luci/menu.d")
    original = folder / "luci-mod-system.json"
    menu = json.loads((src / original).read_text())
    if menu["admin/system/plugins"]["action"].get("path") != "system/plugins":
        raise ValueError("Unexpected LuCI plugins entry")
    # No title means no menu item. Keep bookmarks from old sessions usable.
    menu["admin/system/plugins"] = {"action": {"type": "alias", "path": "admin/home"}}
    # LuCI now gives language and style its own ACL and view. Slot 2 is
    # reserved for Access settings. Keep the upstream permission check.
    style = menu["admin/system/style"]
    if style["action"].get("path") != "system/style" or style["depends"].get("acl") != ["luci-mod-system-style"]:
        raise ValueError("Unexpected LuCI language settings")
    style["order"] = 3
    # Keep native editor routes and permission checks, group them under settings.
    del menu["admin/system/admin"]["title"]
    (dest / folder).mkdir(parents=True, exist_ok=True)
    (dest / original).write_text(json.dumps(menu, ensure_ascii=False, indent=2) + "\n")
    native = folder / "luci-mod-network.json"
    network = json.loads((src / native).read_text())
    for name in ("network", "wireless", "routes", "dhcp", "dns"):
        del network["admin/network/" + name]["title"]
    (dest / native).write_text(json.dumps(network, ensure_ascii=False, indent=2) + "\n")
    # Change only the menu's session cache key, never the login or UCI drafts.
    digest = hashlib.sha256()
    for config in sorted((dest / folder).glob("*.json")):
        digest.update(config.read_bytes())
    key = "menu.ax." + digest.hexdigest()[:16]
    path = Path("www/luci-static/resources/ui.js")
    text = (src / path).read_text()
    if text.count("LocalData('menu'") != 3:
        raise ValueError("Unexpected LuCI menu cache")
    (dest / path).parent.mkdir(parents=True, exist_ok=True)
    (dest / path).write_text(text.replace("LocalData('menu'", f"LocalData('{key}'"))
    # Keep stock wrapping and horizontal alignment, including mobile breadcrumbs.
    path = Path("www/luci-static/bootstrap/cascade.css")
    css = (src / path).read_text()
    if css.count("footer{padding-top:17px;") != 1 or css.count("footer span{margin-bottom:1em}") != 1:
        raise ValueError("Unexpected LuCI footer")
    css = css.replace("footer{padding-top:17px;", "footer{padding-top:4px;")
    css = css.replace("footer span{margin-bottom:1em}", "footer span{margin-bottom:2px}")
    (dest / path).parent.mkdir(parents=True, exist_ok=True)
    (dest / path).write_text(css)


if __name__ == "__main__":
    prepare(*map(Path, sys.argv[1:]))
