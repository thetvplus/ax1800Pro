#!/bin/sh
# Isolated guest only. Both active slots must use the local labcheck server.
set -eu
ctl=/usr/libexec/axctl
run=/tmp/axgate
pid=$(pidof labcheck)
[ -x /usr/bin/labcheck ] && [ -n "$pid" ] || exit 2
servers=$(jsonfilter -i "$run/config.yaml" -e '@.proxies[*].server')
[ "$servers" = "$(printf '127.0.0.1\n127.0.0.1')" ] || exit 2
dir=$(mktemp -d)
cleanup() {
 kill -CONT "$pid"
 rm -rf "$dir"
}
trap cleanup EXIT
kill -STOP "$pid"
echo '{"op":"probe"}' | "$ctl" > "$dir/probe" &
job=$!
sleep 1
kill -0 "$job"
echo '{"op":"status"}' | "$ctl" > "$dir/state"
[ -n "$(jsonfilter -i "$dir/state" -e '@.revision')" ]
# Replace the plan as a concurrent apply would. No actual slot changes needed.
cp -p "$run/watch.json" "$dir/watch"
mv "$dir/watch" "$run/watch.json"
kill -CONT "$pid"
wait "$job"
grep -q '配置版本已变更' "$dir/probe"
echo 'Status available during delayed probe. Stale selection rejected.'
