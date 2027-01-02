"""Generate a local access card. Only a hash of the root password enters the image."""
import secrets
import string
import subprocess
import sys
from pathlib import Path

stage, work = map(Path, sys.argv[1:3])
image = {"upgrade": "03 升级候选包", "ram": "02 临时启动镜像"}[sys.argv[3]]

def password():
    chars = "".join(c for c in string.ascii_letters + string.digits if c not in "Il1oO0")
    return "".join(secrets.choice(chars) for _ in range(18))

root, wifi = password(), password()
ssid = "AX1800-" + secrets.token_hex(2).upper()
shadow = subprocess.check_output(["openssl", "passwd", "-6", "-stdin"], input=(root+"\n").encode()).decode().strip()
assert shadow.startswith("$6$")
template = (work / "base/etc/shadow").read_text(encoding="ascii")
if not template.startswith("root::") or template.count("root:") != 1:
    raise SystemExit("Unexpected base shadow file")
target = stage / "etc/shadow"
target.write_text(template.replace("root::", f"root:{shadow}:", 1), encoding="ascii")
target.chmod(0o600)
first = stage / "etc/ax-first"
first.write_text(f"{ssid} {wifi}\n", encoding="ascii")
first.chmod(0o600)
card = work / "access.txt"
card.write_text(f"""AX1800 Pro | RE-SS-01 · 仅限本批次 {image}
管理入口  https://192.168.2.1/
登录账号  root
管理密码  {root}

AP SSID  {ssid}
AP 密钥  {wifi}

本文件及定制镜像含初始凭据，禁止外传。部署后更换管理密码与 AP 密钥。
01 为官方 RAM 镜像，使用上游默认配置。
""", encoding="utf-8")
card.chmod(0o600)
