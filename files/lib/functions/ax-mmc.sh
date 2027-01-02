# RE-SS-01 only. Do not accept the first match when two GPT labels agree.
ax_mmc_part() {
 local dev
 dev=$(awk -v name="$1" '
  $0 == "PARTNAME=" name {
   depth = split(FILENAME, path, "/")
   dev = path[depth-1]
   n++
  }
  END { if (n != 1 || dev !~ /^mmcblk[0-9]+p[0-9]+$/) exit 1; print dev }
 ' /sys/class/block/mmcblk*p*/uevent) || return 1
 [ -b "/dev/$dev" ] || return 1
 echo "/dev/$dev"
}
