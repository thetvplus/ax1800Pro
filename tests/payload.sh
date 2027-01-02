#!/bin/sh
# Run against an isolated copy. Never add test files to the working overlay.
set -eu
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
repo=$PWD
bash scripts/stage.sh "$tmp/src"
python3 -B - "$tmp" <<'PY'
import hashlib
import json
import shutil
import struct
import sys
from pathlib import Path
from scripts.luci_menu import LABELS, catalog, message_id
from scripts.overlay import overlay_paths, verify_overlay

tmp = Path(sys.argv[1])
stage, image = tmp/"stage", tmp/"image"
shutil.copytree(tmp/"src/files", stage)
# Exercise the actual bilingual menu generator before filling in other fixtures.
titles = {entry["title"] for file in (stage/"usr/share/luci/menu.d").glob("*.json")
          for entry in json.loads(file.read_text()).values() if "title" in entry}
native = {"Network", "Services", "Status", "System"}
if titles - native != set(LABELS) - {"Refresh log"}:
    raise SystemExit("LuCI labels and custom menu titles differ")
catalog(stage)
lmo = (stage/"usr/lib/lua/luci/i18n/axgate.zh-cn.lmo").read_bytes()
offset, = struct.unpack(">I", lmo[-4:])
records = list(struct.iter_unpack(">IIII", lmo[offset:-4]))
if len(records) != len(LABELS) or records != sorted(records):
    raise SystemExit("Invalid LuCI catalog index")
messages = {key: lmo[start:start+length].decode() for key, count, start, length in records if count == 1}
# IDs checked against LuCI on the target, one for each msgid length modulo four.
known = {"Home": 0xc7b87b77, "Schedules": 0x0e640254, "Device information": 0x411eab3d, "Refresh log": 0xd657fa29}
for label, zh in LABELS.items():
    if messages.get(known.get(label, message_id(label))) != zh:
        raise SystemExit(f"Incorrect translation for {label}")
for name in overlay_paths() | {"etc/ax-first", "etc/shadow"}:
    path = stage/name
    if not path.exists():
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(name)
shutil.copytree(stage, image)
(image/"etc/shadow").write_text("different service accounts")
manifest = verify_overlay(stage, image)
for name in ["etc/ax-first", "etc/shadow", "etc/uci-defaults/99-ax"]:
    if name in manifest or hashlib.sha256((stage/name).read_bytes()).hexdigest() in manifest:
        raise SystemExit(f"Unexpected file in runtime list: {name}")
if "  /usr/bin/mihomo\n" not in manifest or "  /etc/init.d/axclock\n" not in manifest:
    raise SystemExit("Incomplete runtime list")

def reject(reason):
    try:
        verify_overlay(stage, image)
    except ValueError:
        return
    raise SystemExit(f"Accepted {reason}")

extra = stage/"etc/private"
extra.touch()
reject("unreviewed file")
extra.unlink()
changed = image/"etc/init.d/axclock"
changed.write_text("stale service")
reject("changed file")
changed.unlink()
changed.symlink_to(stage/"etc/init.d/axclock")
reject("indirect file")
changed.unlink()
shutil.copyfile(stage/"etc/init.d/axclock", changed)
changed.parent.rename(image/"indirect")
changed.parent.symlink_to("../indirect", target_is_directory=True)
reject("indirect directory")
PY
cd "$tmp/src"
mkdir scripts
cp "$repo/scripts/firmware.files" scripts/
touch cmd/axctl/excluded_test.go
bash "$repo/scripts/stage.sh" "$tmp/clean"
test ! -e "$tmp/clean/cmd/axctl/excluded_test.go"

reject() {
 if bash "$repo/scripts/stage.sh" "$tmp/rejected" >/dev/null 2>&1; then
  echo "Unexpected firmware input accepted: $1" >&2
  exit 1
 fi
 test ! -e "$tmp/rejected"
}
for path in files/usr/libexec/labcheck files/usr/libexec/radio-control.sh files/www/ui.test.cjs cmd/axctl/debug.go; do
 touch "$path"
 reject "$path"
 rm "$path"
done
rm files/usr/libexec/ax-run
reject 'missing ax-run'
ln -s "$repo/files/usr/libexec/ax-run" files/usr/libexec/ax-run
reject 'symlink to ax-run'
echo 'Verified isolated production inputs'
