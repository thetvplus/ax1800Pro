#!/bin/sh
# Exercise the installed hook in a private stand-in for the boot tmpfs.
set -eu
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
cd "$tmp"
mkdir axgate
sed -e 's|/tmp/axgate/|./axgate/|g' -e 's|/var/state/dnsmasqsec|./dnsmasqsec|g' \
    -e 's|/proc/uptime|./uptime|g' "$OLDPWD/files/etc/hotplug.d/ntp/20-ax-clock" >hook
echo '28.65 45.09' >uptime
ACTION=step sh hook
test ! -e axgate/ntp-step
touch axgate/proxy-wait
for event in stratum periodic unsync ''; do
 ACTION="$event" sh hook
 test ! -e axgate/ntp-step
done
before=$(date +%s)
ACTION=step sh hook
read -r up wall <axgate/ntp-step
test "$up" = 28
test "$wall" -ge "$before"
test "$wall" -le "$(date +%s)"
test "$(stat -c %a axgate/ntp-step)" = 600
test ! -e dnsmasqsec
touch dnsmasqsec
echo '58.2 60.1' >uptime
ACTION=step sh hook
read -r up wall <axgate/ntp-step
test "$up" = 28
echo 'NTP step hook passed'
