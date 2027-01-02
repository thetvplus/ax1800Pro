#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
src="${AX_CACHE:-$PWD/cache}"
sh tests/payload.sh
sh tests/ntp.sh
if command -v chroot >/dev/null && command -v ldd >/dev/null && unshare -Urn true 2>/dev/null; then
 sh tests/radio-control.sh
else
 echo 'Skipping isolated radio test (requires chroot, ldd and user/network namespaces)'
fi
bash scripts/mihomo.sh amd64 "$tmp/mihomo"
export TEST_ASSETS="$src"
export TEST_MIHOMO="$tmp/mihomo"
if command -v ip >/dev/null && unshare -Urn true 2>/dev/null; then
 unshare -Urn sh -ec 'ip link set lo up; exec python3 tests/tproxy_udp.py'
 # shellcheck disable=SC2016
 unshare -Urn sh -ec 'ip link set lo up; ip addr add 192.168.90.3/32 dev lo; for i in 12 13 14 15; do ip addr add 192.0.2.$i/32 dev lo; done; exec python3 tests/proxy_signals.py'
 unshare -Urn sh -ec 'ip link set lo up; ip addr add 203.0.113.2/32 dev lo; export TEST_CDN_NS=1; exec go test -run "^TestMihomoMediaSplit$" -count=1 ./cmd/axctl'
 if command -v nft >/dev/null; then
  python3 tests/firewall.py
  if command -v nsenter >/dev/null; then
   python3 tests/wired.py
  else
   echo 'Skipping wired network test (requires nsenter)'
  fi
 else
  echo 'Skipping isolated firewall test (requires nft)'
 fi
else
 echo 'Skipping UDP, proxy signals, shared CDN and firewall tests (requires ip and network namespaces)'
fi
go test -count=1 -v ./...
go vet ./...
shellcheck -s sh -e SC1091,SC2034,SC2016,SC2148,SC3043,SC2317 files/usr/libexec/* files/etc/uci-defaults/* files/etc/init.d/* files/lib/*/*.sh files/etc/hotplug.d/*/*
shellcheck -s bash scripts/*.sh
shellcheck -s sh tests/*.sh
if command -v node >/dev/null; then
 node --check files/www/luci-static/resources/axenglish.js
 node --check files/www/luci-static/resources/view/axgate.js
 node --test tests/wireless.cjs tests/services.cjs tests/drive.cjs tests/locale.cjs
fi
