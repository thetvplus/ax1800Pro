#!/bin/sh
# Run only on the Linux build host. A private root contains no real radio,
# network, credentials, persistent settings or OpenWrt commands.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/dev" "$tmp/etc/init.d" "$tmp/etc/axgate" "$tmp/tmp/axgate" \
    "$tmp/sys/class/net/phy0-ap0" "$tmp/proc/net" "$tmp/tmp/.uci" \
    "$tmp/sys/class/net/wan" "$tmp/proc/sys/kernel/random"
touch "$tmp/dev/null" "$tmp/proc/net/route" "$tmp/.ax-radio-fixture"
echo 8 > "$tmp/sys/class/net/phy0-ap0/ifindex"
echo boot > "$tmp/proc/sys/kernel/random/boot_id"
echo 6 > "$tmp/sys/class/net/wan/ifindex"
echo 1 > "$tmp/sys/class/net/wan/carrier_changes"
cp -L /bin/sh "$tmp/bin/sh"
ldd /bin/sh | awk '{for(i=1;i<=NF;i++)if ($i ~ /^\//) print $i}' |
while read -r lib; do install -D "$lib" "$tmp$lib"; done
cat > "$tmp/bin/iw" <<'EOF'
#!/bin/sh
case "$*" in
 'dev phy0-ap0 station dump') printf %s "$CLIENTS";;
 'dev phy0-ap0 survey dump')
    if [ -e /scanned ]; then printf %s "$AFTER"; else printf %s "$BEFORE"; fi;;
 'dev phy0-ap0 scan freq '*" passive") echo "$*" >> /scanned; exit "${FAIL_SCAN:-0}";;
 'dev phy0-ap0 info'|'dev phy1-ap0 info')
    n=27
    if [ -e /limit ]; then read -r n < /limit; fi
    echo "txpower $n.00 dBm";;
 'dev phy0-ap0 set txpower auto') echo "$*" >> /power; echo 27 > /limit;;
 'dev phy0-ap0 set txpower limit '*|'dev phy1-ap0 set txpower limit '*)
    echo "$*" >> /power
    if [ -z "$IGNORE_CAP" ]; then echo "$(($6 / 100))" > /limit; fi;;
 *) exit 1;;
esac
EOF
cat > "$tmp/bin/ubus" <<'EOF'
#!/bin/sh
echo "$2 $3" >> /calls
case "$2 $3" in
 'uci get') printf %s "$RADIOS";;
 'hostapd.phy0-ap0 get_status')
    [ -z "$NO_AP" ] || exit 1
    echo '{"freq":5785,"status":"ENABLED"}';;
 'hostapd.phy0-ap0 get_clients')
    if [ -e /scanned ] && [ -n "$JOIN" ]; then echo '{"freq":5785,"clients":{"new":{}}}'
    else echo '{"freq":5785,"clients":{}}'; fi;;
 'hostapd.phy0-ap0 switch_chan') echo "$4" >> /switched;;
 *) exit 1;;
esac
EOF
cat > "$tmp/etc/init.d/axclock" <<'EOF'
#!/bin/sh
test "$1" = running
EOF
chmod +x "$tmp/bin/iw" "$tmp/bin/ubus" "$tmp/etc/init.d/axclock"
CGO_ENABLED=0 go test -c -o "$tmp/radio.test" ./cmd/axctl
unshare -Urn chroot "$tmp" /radio.test -test.v -test.run '^TestIsolatedRadio$'
