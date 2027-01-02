#!/bin/sh
# For the isolated OpenWrt VM. Exercise the actual UCI helpers against fixtures.
set -e
lab="$(mktemp -d /tmp/axradio.XXXXXX)"
trap 'rm -rf "$lab"' EXIT
export UCI_CONFIG_DIR="$lab" AX_TEST_DIR="$lab"
mkdir -p "$lab/stage"
cat >"$lab/wireless" <<'EOF'
config wifi-device 'radio1'
 option type 'mac80211'
 option band '2g'
config wifi-iface 'default_radio1'
 option device 'radio1'
 option mode 'ap'
 option ssid 'OpenWrt'
 option network 'lan'
 option disabled '1'
config wifi-device 'radio0'
 option type 'mac80211'
 option band '5g'
config wifi-iface 'default_radio0'
 option device 'radio0'
 option mode 'ap'
 option ssid 'OpenWrt'
 option network 'lan'
 option disabled '1'
EOF
cat >"$lab/uci" <<'EOF'
#!/bin/sh
exec /sbin/uci -c "$AX_TEST_DIR" -t "$AX_TEST_DIR/stage" "$@"
EOF
cat >"$lab/ubus" <<'EOF'
#!/bin/sh
if [ "$3" = up ] && [ -f "$AX_TEST_DIR/fail" ]; then exit 1
elif [ "$3" = status ]; then echo '{"radio1":{"up":true},"radio0":{"up":true}}'
else echo "$*" >>"$AX_TEST_DIR/actions"; fi
EOF
chmod 700 "$lab/uci" "$lab/ubus"
export PATH="$lab:$PATH"
sed "s|/etc/ax-first|$lab/first|g; s/^\\[ .*board_name.*$/true/" /usr/libexec/ax-first >"$lab/setup"
sed "s|/tmp/axgate/ap-paused|$lab/markers|g" /usr/libexec/ax-ap >"$lab/switch"
echo 'Mock-First ephemeral-test-code' >"$lab/first"
sh "$lab/setup"
[ "$(uci get wireless.default_radio1.disabled)" = 0 ]
[ "$(uci get wireless.default_radio1.encryption)" = psk2 ]
[ "$(uci get wireless.default_radio0.disabled)" = 1 ]
[ ! -e "$lab/first" ]
uci set wireless.default_radio1.mode=sta
uci set wireless.default_radio1.network=wwan
uci set wireless.default_radio0.disabled=0
uci commit wireless
: > "$lab/actions"
sh "$lab/switch" down
touch "$lab/fail"
if sh "$lab/switch" up; then exit 1; fi
[ -f "$lab/markers/radio0" ]
rm "$lab/fail"
sh "$lab/switch" up
[ ! -f "$lab/markers/radio0" ]
[ "$(wc -l < "$lab/actions")" = 2 ]
grep 'down.*radio0' "$lab/actions"
grep 'up.*radio0' "$lab/actions"
if grep -q 'radio1' "$lab/actions"; then exit 1; fi
echo 'Verified first encrypted AP and selective AP stop/start with simulated radios.'
