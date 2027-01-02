#!/bin/sh
# Isolated OpenWrt guest only. Requires a disposable Hosts table, no feeds.
set -eu
ax=/usr/libexec/axctl
[ -x /usr/bin/labcheck ] && [ ! -e /etc/axgate/feeds.json ] || exit 2
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
mkfifo "$dir/stream"
printf '{"op":"replace"}\nold.example.org\n' | "$ax" > "$dir/initial"
rev=$(jsonfilter -i "$dir/initial" -e '@.revision')
[ -n "$rev" ]
"$ax" < "$dir/stream" > "$dir/result" &
worker=$!
exec 3>"$dir/stream"
printf '{"op":"merge","revision":"%s"}\nnew.example.org\n' "$rev" >&3
# Exceed the guest pipe buffer and axctl's header buffer before pausing.
awk 'BEGIN {for (i = 0; i < 20000; i++) print "# still streaming"}' >&3
echo '{"op":"status"}' | "$ax" > "$dir/state"
echo '{"op":"hosts-off"}' | "$ax" > "$dir/pause"
exec 3>&-
wait "$worker"
[ "$(jsonfilter -i "$dir/state" -e '@.revision')" = "$rev" ]
[ "$(jsonfilter -i "$dir/pause" -e '@.hosts.Enabled')" = false ]
grep -q '配置版本已变更' "$dir/result"
echo '{"op":"status"}' | "$ax" > "$dir/final"
[ "$(jsonfilter -i "$dir/final" -e '@.hosts.Enabled')" = false ]
[ "$(jsonfilter -i "$dir/final" -e '@.hosts.Count')" = 1 ]
echo 'Concurrent pause kept the original Hosts table. Late import rejected.'
