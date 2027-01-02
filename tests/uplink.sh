#!/bin/sh
# Run inside a fresh user/network namespace. Fixed addresses model DHCP
# leases. This tests route selection, not association or a DHCP server.
set -eu
if [ "${1:-}" != --isolated ]; then
 exec unshare -Urn sh "$0" --isolated "$(readlink /proc/self/ns/net)"
fi
test "$(readlink /proc/self/ns/net)" != "$2"
test "$(ip -o link show | wc -l)" -eq 1
cd "$(dirname "$0")/.."
metric() {
 sed -n "s/.*network\.$1\.metric='\([0-9]*\)'.*/\1/p" files/etc/uci-defaults/99-ax
}
selects() {
 sleep .15
 ip -4 route get 198.51.100.1 | grep -w "dev $1"
}
ip link set lo up
for pair in wan:cable phy0-sta0:radio lan1:pc; do
 ip link add "${pair%:*}" type veth peer name "${pair#*:}"
 ip link set "${pair%:*}" up
done
ip link set radio up
ip addr add 203.0.113.1/24 dev lan1
ip addr add 192.0.2.10/24 metric "$(metric wwan)" dev phy0-sta0
ip route add default via 192.0.2.1 dev phy0-sta0 metric "$(metric wwan)"
selects phy0-sta0
ip link set pc up
ip link set cable up
selects phy0-sta0
ip addr add 192.0.2.20/24 metric "$(metric wan)" dev wan
ip route add default via 192.0.2.1 dev wan metric "$(metric wan)"
# The test namespace has no OpenWrt configuration or disk. Record the
# LAN-only notification without running the host's management binary.
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
# shellcheck disable=SC2016
sed -e 's@/usr/libexec/axctl lan@echo "$INTERFACE" >>"$AX_EVENTS"@' \
 -e 's@/usr/libexec/axctl @echo >>"$AX_RESETS" @' files/etc/hotplug.d/iface/91-ax-uplink >"$tmp/hook"
export AX_RESETS="$tmp/resets"
export AX_EVENTS="$tmp/events"
for target in wan:wan wwan:phy0-sta0 lan:lan1; do
 ACTION=ifup INTERFACE="${target%:*}" DEVICE="${target#*:}" sh "$tmp/hook"
done
ACTION=ifupdate INTERFACE=lan IFUPDATE_ADDRESSES=0 sh "$tmp/hook"
test "$(grep -cx wired-reset "$AX_RESETS")" = 1
test "$(grep -cx wifi-reset "$AX_RESETS")" = 1
test "$(cat "$AX_EVENTS")" = lan
ACTION=ifupdate INTERFACE=lan IFUPDATE_ADDRESSES=1 sh "$tmp/hook"
test "$(grep -cx lan "$AX_EVENTS")" = 2
test "$(cat /proc/sys/net/ipv4/conf/lan1/ignore_routes_with_linkdown)" = 0
selects wan
for run in 1 2 3; do
 echo "Cycle $run"
 ip link set cable down
 selects phy0-sta0
 ip link set cable up
 selects wan
done
ip link set radio down
selects wan
ip link set radio up
selects wan
ip route del default via 192.0.2.1 dev wan metric "$(metric wan)"
selects phy0-sta0
ip route get 203.0.113.11 | grep -w 'dev lan1'
