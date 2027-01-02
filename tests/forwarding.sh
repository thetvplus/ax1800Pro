#!/bin/sh
# Read-only regression checks for an isolated OpenWrt guest with the
# tests/loopback server and a virtual LAN client already provisioned.
set -eu
case "$1" in up|down) ;; *) exit 2;; esac
[ "$(ip -4 rule show | grep -c '^10180:')" = 1 ]
ip -4 rule show | grep -q '^10180:.*fwmark 0x1800 iif br-lan lookup 180$'
ip -4 route show table 180 | grep -q '^local default dev lo '
ip -4 route get 203.0.113.10 from 192.168.2.109 iif br-lan mark 0x1800 | grep -q '^local .*dev lo table 180 '
if ip -4 route get 203.0.113.10 mark 0x1800 2>/dev/null | grep -q 'table 180'; then
 echo 'Local traffic matched LAN policy' >&2
 exit 1
fi
if [ "$1" = down ]; then
 if nft list table inet axgate >/dev/null 2>&1; then exit 1; fi
 echo 'Proxy interception disabled'
 exit 0
fi
nft list chain inet axgate capture | grep -q 'tproxy ip to 127.0.0.1:7895'
nft list chain inet axgate guard | grep -q 'drop'
ip netns exec axclient /usr/bin/labcheck tcp
ip netns exec axclient /usr/bin/labcheck udp
