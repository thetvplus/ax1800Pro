#!/bin/sh
# Only for the disposable loopback VM. Simulate a lost DNS forwarding file
# and a slow dnsmasq start while reapplying the same active proxy profile.
set -eu
[ -x /usr/bin/labcheck ] && [ -s /tmp/axdns/forward.conf ] || exit 2
pid=$(pidof mihomo)
profile=$(ls -i /etc/axgate/current.json)
dir=$(mktemp -d)
init=/etc/init.d/dnsmasq
cp -p "$init" "$dir/init"
cp -p /tmp/axdns/forward.conf "$dir/forward"
cleanup() {
 cp -p "$dir/init" "$init"
 if [ ! -s /tmp/axdns/forward.conf ]; then cp -p "$dir/forward" /tmp/axdns/forward.conf; fi
 rm -rf "$dir"
}
trap cleanup EXIT
grep -q '^start_service() {' "$init"
sed -i '/^start_service() {/a\	sleep 9' "$init"
rm /tmp/axdns/forward.conf
touch /tmp/axgate/pending-dns
echo '{"op":"on"}' | /usr/libexec/axctl > "$dir/state"
[ "$(jsonfilter -i "$dir/state" -e '@.running')" = true ]
[ "$(jsonfilter -i "$dir/state" -e '@.dnsPending')" = false ]
if jsonfilter -i "$dir/state" -e '@.error' >/dev/null; then exit 1; fi
[ "$profile" = "$(ls -i /etc/axgate/current.json)" ]
[ "$pid" = "$(pidof mihomo)" ]
[ ! -e /tmp/axgate/pending-dns ]
[ "$(cat "$dir/forward")" = "$(cat /tmp/axdns/forward.conf)" ]
nslookup localhost 127.0.0.1 | grep -q 'Address: 127\.0\.0\.1'
echo 'DNS restored after slow start without changing the proxy process or saved profile.'
