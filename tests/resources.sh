#!/bin/sh
# Check kernel-enforced budgets on running procd services. No load generation.
set -eu
kind="$1"
case "$kind" in
 proxy)
  name=axgate
  if [ "$(awk '/^MemTotal:/ {print $2}' /proc/meminfo)" -ge 655360 ]; then
   high=160; max=224
  else
   high=96; max=144
  fi
  ;;
 drive) name=axdrive; high=32; max=64;;
 *) exit 2;;
esac
group="/sys/fs/cgroup/services/$name/instance1"
if [ ! -r "$group/memory.high" ] || [ ! -r "$group/memory.max" ]; then
 echo "Missing memory controller for $kind" >&2
 exit 1
fi
[ "$(cat "$group/memory.high")" = "$((high * 1048576))" ]
[ "$(cat "$group/memory.max")" = "$((max * 1048576))" ]
if [ "$kind" = proxy ]; then
 grep -qx "$(pidof mihomo)" "$group/cgroup.procs"
else
 [ -x /etc/rc.d/K13axdrive ]
 for file in /etc/rc.d/S*axdrive; do [ ! -e "$file" ]; done
 part=$(awk '$5 == "/mnt/axdata" {print $3}' /proc/self/mountinfo)
 disk=$(cat "/sys/dev/block/$part/../dev")
 grep -q "^$disk rbps=5242880 wbps=5242880 " "$group/io.max"
 echo "drive io.max $disk read/write 5 MiB/s"
fi
for service in network dnsmasq dropbear axgate; do
 for file in "/sys/fs/cgroup/services/$service"/*/io.max; do
  [ ! -e "$file" ] || [ -z "$(cat "$file")" ]
 done
 [ "$service" != axgate ] || continue
 for file in "/sys/fs/cgroup/services/$service"/*/memory.max; do
  [ ! -e "$file" ] || [ "$(cat "$file")" = max ]
 done
done
echo "$kind memory.high=$high MiB memory.max=$max MiB"
