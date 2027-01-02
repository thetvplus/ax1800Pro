package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"syscall"
)

var staleErr = errors.New("配置版本已变更，刷新状态后重新提交")
var busyErr = errors.New("配置事务执行中，稍后重试")

func tryLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, diskErr
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, busyErr
	}
	return f, nil
}
func locked(path string) bool {
	if !exists(path) {
		return false
	}
	f, err := tryLock(path)
	if err != nil {
		return true
	}
	f.Close()
	return false
}

// Atomic renames change file identity. This lets a stale page detect a new
// subscription or node ordering without rereading the full Hosts table.
func revisionOf(paths ...string) string {
	h := sha256.New()
	// Preserve the existing decimal revision format used by pending jobs
	// and open admin pages. Reuse one buffer for all files in the revision.
	var row [128]byte
	for i, path := range paths {
		var st syscall.Stat_t
		if syscall.Stat(path, &st) == nil {
			buf := strconv.AppendInt(row[:0], int64(i), 10)
			buf = strconv.AppendUint(append(buf, '/'), st.Dev, 10)
			buf = strconv.AppendUint(append(buf, '/'), st.Ino, 10)
			for _, n := range [...]int64{st.Size, st.Mtim.Sec, st.Mtim.Nsec} {
				buf = strconv.AppendInt(append(buf, '/'), n, 10)
			}
			h.Write(append(buf, ';'))
		}
	}
	var digest [sha256.Size]byte
	return hex.EncodeToString(h.Sum(digest[:0])[:16])
}
func revision() string {
	return revisionOf(current, previous, timetable, driveKey, accessFile, hostsDir+"/active/block", hostsDir+"/disabled", feeds.file(), subscriptions.file(), startupFile, wiredHome, powerFile, powerTrial)
}
