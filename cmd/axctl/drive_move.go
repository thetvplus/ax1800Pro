package main

import (
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

func roomForEntry(root *os.Root, dir string) bool {
	parent, e := root.Open(dir)
	if e != nil {
		return false
	}
	defer parent.Close()
	names, e := parent.Readdirnames(1000)
	return (e == nil || e == io.EOF) && len(names) < 1000
}

// Moving a folder must not push its descendants beyond the browser's path
// limits. Bound validation work, and never follow symlinks on this walk.
func fitsTree(root *os.Root, from, to string) bool {
	if len(to) <= len(from) && strings.Count(to, "/") <= strings.Count(from, "/") {
		return true
	}
	count := 0
	return fs.WalkDir(root.FS(), from, func(name string, d fs.DirEntry, e error) error {
		count++
		dst := to + strings.TrimPrefix(name, from)
		if e != nil || count > 10000 || len(dst) > 1024 || strings.Count(dst, "/") > 12 || d.Type()&os.ModeSymlink != 0 {
			return fs.ErrInvalid
		}
		return nil
	}) == nil
}

func (d *cloud) move(w http.ResponseWriter, from, to string) {
	src, dst := path.Dir(from), path.Dir(to)
	if !safePath(d.root, from, false) || !safePath(d.root, to, true) || strings.HasPrefix(to, from+"/") {
		driveError(w, "无法移动到此位置", "Cannot move to this location", 400)
		return
	}
	if src != dst && !roomForEntry(d.root, dst) {
		driveError(w, "目标目录不可用或已满", "Destination folder unavailable or full", 409)
		return
	}
	if !fitsTree(d.root, from, to) {
		driveError(w, "目录过大或路径过长", "Folder too large or path too long", 409)
		return
	}
	a, e := d.root.Open(src)
	if e != nil {
		driveError(w, "原目录不可用", "Source folder unavailable", 409)
		return
	}
	defer a.Close()
	b, e := d.root.Open(dst)
	if e != nil {
		driveError(w, "目标目录不可用", "Destination folder unavailable", 409)
		return
	}
	defer b.Close()
	if unix.Renameat2(int(a.Fd()), path.Base(from), int(b.Fd()), path.Base(to), unix.RENAME_NOREPLACE) != nil {
		driveError(w, "目标名称已存在或无法移动", "Name already taken or move failed", 409)
		return
	}
	if b.Sync() != nil || src != dst && a.Sync() != nil {
		driveError(w, "目录已变化，无法确认落盘。请刷新核对。", "Directory changed, but the write could not be confirmed. Refresh and check.", 500)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
