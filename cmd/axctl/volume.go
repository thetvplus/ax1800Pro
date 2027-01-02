package main

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"syscall"
)

// One confirmed 64 GB RE-SS-01 layout. "primary" is also used for
// unrelated partitions, so the label alone must never grant access.
const (
	dataBlock = "/dev/mmcblk0p24"
	blockInfo = "/sys/class/block/mmcblk0p24/"
	binding   = data + "/volume.json"
)

type volumeID struct{ PartUUID, UUID string }

var partID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func primaryIdentity(board, info, start, size string, sb []byte) (volumeID, bool) {
	fields := map[string]string{}
	for _, line := range strings.Split(info, "\n") {
		key, value, _ := strings.Cut(line, "=")
		fields[key] = value
	}
	if board != "jdcloud,re-ss-01" || fields["PARTN"] != "24" || fields["PARTNAME"] != "primary" ||
		!partID.MatchString(fields["PARTUUID"]) || start != "4810752" || size != "114972637" ||
		len(sb) != 1024 || binary.LittleEndian.Uint16(sb[56:]) != 0xef53 {
		return volumeID{}, false
	}
	id := volumeID{fields["PARTUUID"], hex.EncodeToString(sb[104:120])}
	return id, id.UUID != strings.Repeat("0", 32) && strings.Trim(id.PartUUID, "0-") != ""
}

func sysText(path string) string {
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

func primaryVolume() (volumeID, bool) {
	var block syscall.Stat_t
	if syscall.Lstat(dataBlock, &block) != nil || block.Mode&syscall.S_IFMT != syscall.S_IFBLK ||
		block.Rdev != 179<<8|24 || sysText(blockInfo+"dev") != "179:24" {
		return volumeID{}, false
	}
	f, e := os.Open(dataBlock)
	if e != nil {
		return volumeID{}, false
	}
	defer f.Close()
	var sb [1024]byte
	if _, e = f.ReadAt(sb[:], 1024); e != nil {
		return volumeID{}, false
	}
	return primaryIdentity(sysText("/tmp/sysinfo/board_name"), sysText(blockInfo+"uevent"),
		sysText(blockInfo+"start"), sysText(blockInfo+"size"), sb[:])
}

func boundVolume(id volumeID) bool {
	var saved volumeID
	b, err := os.ReadFile(binding)
	return err == nil && json.Unmarshal(b, &saved) == nil && saved == id
}

func mountAvailable(table, dev string) bool {
	for _, line := range strings.Split(strings.TrimSpace(table), "\n") {
		a := strings.Fields(line)
		if len(a) < 6 || a[2] == dev || a[4] == driveMount || strings.HasPrefix(a[4], driveMount+"/") {
			return false
		}
	}
	return true
}

// Enrollment is available only to the local administrator, never over LuCI.
// A boot or web retry can mount only the previously enrolled filesystem.
func mountDrive(enroll bool) error {
	lock, e := tryLock(run + "/volume.lock")
	if e != nil {
		return e
	}
	defer lock.Close()
	id, ok := primaryVolume()
	if !ok || !enroll && !boundVolume(id) {
		return errors.New("数据分区与本机绑定记录不符，已停止挂载")
	}
	if enroll && (exists(binding) || exists(driveKey)) {
		return errors.New("已有绑定或文件服务凭据，不能覆盖")
	}
	if v, _ := volume(); v != "" && !enroll {
		return nil
	}
	holders, err := os.ReadDir(blockInfo + "holders")
	swaps := sysText("/proc/swaps")
	if err != nil || len(holders) > 0 || swaps == "" || strings.Contains(swaps, "mmcblk0p24") ||
		!mountAvailable(sysText("/proc/self/mountinfo"), "179:24") {
		return errors.New("数据分区或挂载点已被占用")
	}
	if err = os.Mkdir(driveMount, 0700); err != nil && !os.IsExist(err) {
		return diskErr
	}
	dir, err := os.Lstat(driveMount)
	if err != nil || !dir.IsDir() {
		return errors.New("挂载点不是独立目录")
	}
	if files, err := os.ReadDir(driveMount); err != nil || len(files) != 0 {
		return errors.New("挂载目录不为空")
	}
	const flags = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOATIME
	if err = syscall.Mount(dataBlock, driveMount, "ext4", flags, "errors=remount-ro"); err != nil {
		return errors.New("挂载失败，请检查 ext4 文件系统及系统日志")
	}
	if enroll {
		// Never publish an unreviewed pre-existing directory on first use.
		if _, err = os.Lstat(driveMount + "/AX-Cloud"); !os.IsNotExist(err) {
			syscall.Unmount(driveMount, 0)
			return errors.New("已有 AX-Cloud 目录，需先核对原数据")
		}
		if err = saveJSON(binding, id); err != nil {
			syscall.Unmount(driveMount, 0)
			return err
		}
	}
	if v, _ := volume(); v == "" {
		syscall.Unmount(driveMount, 0)
		if enroll {
			os.Remove(binding)
		}
		return errors.New("挂载校验未通过，已停止文件服务")
	}
	return nil
}
