package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"math/bits"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"
)

const hostsDir = "/etc/axhosts"

type stats struct {
	Raw, Duplicates, Ignored, Added, Total int
	Unchanged                              bool
}

func validName(s string) bool {
	if len(s) > 253 || !strings.Contains(s, ".") || strings.HasSuffix(s, ".lan") || strings.HasSuffix(s, ".local") || strings.HasSuffix(s, ".localhost") {
		return false
	}
	for {
		label, tail, more := strings.Cut(s, ".")
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
		if !more {
			return label[0] >= 'a' && label[0] <= 'z'
		}
		s = tail
	}
}

// The index stores 1-based offsets into names. Compare the full string on
// collisions. A per-import random seed prevents predictable probe chains.
type domainSet struct {
	size, limit int
	stats
	seed  maphash.Seed
	slots []uint32
	names []string
	block strings.Builder
}

// Store unique names in small, append-only blocks. Strings already returned
// by Builder stay valid when the next block starts. Never retain scanner data.
func (s *domainSet) storeName(field []byte) string {
	if s.block.Cap()-s.block.Len() < len(field) {
		s.block.Reset()
		s.block.Grow(16 << 10)
	}
	start := s.block.Len()
	s.block.Write(field)
	return s.block.String()[start:]
}

func (s *domainSet) position(key string) (int, bool) {
	mask := uint64(len(s.slots) - 1)
	for h := maphash.String(s.seed, key); ; h++ {
		i := int(h & mask)
		n := s.slots[i]
		if n == 0 {
			return i, false
		}
		if s.names[n-1] == key {
			return i, true
		}
	}
}

func (s *domainSet) grow(hint int) {
	// Reuse the slice for sorting. The index is a power of two and
	// never exceeds 80% occupancy, so a probe always finds an empty slot.
	// Skip intermediate rehashes without shifting the growth thresholds
	// for later sources in the same import.
	capacity := max(2048, cap(s.names)*4)
	for capacity < hint && capacity < s.limit {
		capacity *= 4
	}
	capacity = min(s.limit, capacity)
	s.slots = make([]uint32, 1<<bits.Len(uint(capacity+capacity/4)))
	names := make([]string, len(s.names), capacity)
	copy(names, s.names)
	s.names = names
	for j, key := range names {
		i, _ := s.position(key)
		s.slots[i] = uint32(j + 1)
	}
}

func newDomains(limit int) *domainSet {
	set := &domainSet{size: 128, limit: limit}
	set.seed = maphash.MakeSeed()
	set.grow(0)
	return set
}

func (set *domainSet) read(src io.Reader, prior bool) error {
	remaining := &io.LimitedReader{R: src, N: maxHosts + 1}
	sc := bufio.NewScanner(remaining)
	for sc.Scan() {
		if err := set.readLine(sc.Bytes(), prior); err != nil {
			return err
		}
	}
	if sc.Err() != nil || remaining.N == 0 {
		return errors.New("文件超过 32 MiB、单行过长或读取中断")
	}
	return nil
}

func (set *domainSet) readLine(raw []byte, prior bool) error {
	raw = bytes.TrimPrefix(raw, []byte("\ufeff"))
	if prior {
		if bytes.HasSuffix(raw, []byte(" #+")) {
			return nil
		}
		if bytes.HasPrefix(raw, []byte("# 0.0.0.0 ")) {
			raw = raw[2:]
		}
	}
	line, _, _ := bytes.Cut(raw, []byte("#"))
	if !utf8.Valid(line) || bytes.IndexByte(line, 0) >= 0 {
		return errors.New("规则编码无效，需 UTF-8 文本")
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil
	}
	if line[0] == '<' {
		return errors.New("响应疑似 HTML，已拒绝导入")
	}
	first := true
	for field := range bytes.FieldsSeq(line) {
		if first {
			first = false
			switch string(field) {
			case "0.0.0.0", "127.0.0.1", "::", "::1":
				continue
			}
			if len(line) != len(field) {
				set.Ignored++
				break
			}
		}
		// Fold the scanner's temporary buffer. Allocate a persistent
		// string only when a genuinely new name enters the set.
		field = bytes.TrimSuffix(field, []byte("."))
		for i, c := range field {
			if c >= 'A' && c <= 'Z' {
				field[i] = c + ('a' - 'A')
			}
		}
		slot, ok := set.position(string(field))
		if ok {
			if !prior {
				set.Raw++
				set.Duplicates++
			}
			continue
		}
		if !validName(string(field)) {
			set.Ignored++
			continue
		}

		set.size += 9 + len(field)
		if len(set.names) >= set.limit || set.size > maxHosts {
			return fmt.Errorf("去重后超过 %d 万条或 32 MiB，保留原表", set.limit/10000)
		}
		if len(set.names) == cap(set.names) {
			set.grow(0)
			slot, _ = set.position(string(field))
		}
		set.names = append(set.names, set.storeName(field))
		set.slots[slot] = uint32(len(set.names))
		if !prior {
			set.Raw++
			set.Added++
		}
	}
	return nil
}

func (set *domainSet) sorted() []string {
	names := set.names
	set.slots = nil
	set.names = nil
	set.block.Reset()
	sort.Strings(names)
	set.Total = len(names)
	return names
}
func (set *domainSet) readImport(in io.Reader) error {
	if err := set.read(in, false); err != nil {
		return err
	}
	if set.Raw == 0 {
		return errors.New("没有有效屏蔽域名，请使用 Hosts 或纯域名列表，不支持 Adblock 表达式")
	}
	set.Total = len(set.names)
	return nil
}

func (set *domainSet) merge(in io.Reader) ([]string, stats, error) {
	if err := set.readImport(in); err != nil {
		return nil, set.stats, err
	}
	names := set.sorted()
	return names, set.stats, nil
}

type hostList struct {
	Path    string `json:"-"`
	Count   int
	Enabled bool
	Sum     string `json:"-"`
}

func readHeader(path string) hostList {
	f, e := os.Open(path)
	if e != nil {
		return hostList{}
	}
	defer f.Close()
	st := hostList{Path: path}
	_, err := fmt.Fscanf(bufio.NewReader(io.LimitReader(f, 128)), "# AX %d %s\n", &st.Count, &st.Sum)
	if err != nil || st.Count < 0 || st.Count > 800000 || len(st.Sum) != 64 {
		return hostList{}
	}
	return st
}

func hostStatus(dir string) hostList {
	if h := readHeader(filepath.Join(dir, "active/block")); h.Path != "" {
		h.Enabled = true
		return h
	}
	return readHeader(filepath.Join(dir, "disabled"))
}

// The header is a hint, not evidence that the file survived an interrupted
// write intact. Verify the canonical body before reusing it or enabling it.
func intact(h hostList) bool { return h.scan(nil) == nil }

var invalidHosts = errors.New("Hosts 完整性校验失败，需整表替换")

// Index only into a private, disposable set. A bad tail invalidates the
// entire result. Hash each line before the parser can fold it in place.
func (h hostList) scan(set *domainSet) error {
	fi, err := os.Lstat(h.Path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxHosts || h.Sum == "" {
		return invalidHosts
	}
	f, err := os.Open(h.Path)
	if err != nil {
		return invalidHosts
	}
	defer f.Close()
	const maxLine = 4096
	buf := maxLine
	if fi.Size() > 64<<10 {
		buf = 16 << 10
	}
	r := bufio.NewReaderSize(io.LimitReader(f, maxHosts+1), buf)
	if header, err := r.ReadSlice('\n'); err != nil || len(header) > maxLine {
		return invalidHosts
	}
	// A published entry is at least "0.0.0.0 a.b\n". Bound the unverified
	// hint by the file length and the device limit. Custom names may be
	// absent from the imported base, so only count the guaranteed minimum.
	if set != nil && h.Count <= set.limit && h.Count <= int(fi.Size())/12 {
		if need := h.Count - maxOverrides; need > cap(set.names)*4 {
			set.grow(need)
		}
	}
	digest := sha256.New()
	count := 0
	for {
		line, err := r.ReadSlice('\n')
		if err == io.EOF && len(line) == 0 {
			break
		}
		if err != nil || len(line) > maxLine {
			return invalidHosts
		}
		switch {
		case bytes.HasPrefix(line, []byte("# !")), bytes.HasPrefix(line, []byte("# 0.0.0.0 ")):
			digest.Write(line)
		case bytes.HasPrefix(line, []byte("0.0.0.0 ")):
			digest.Write(line[8:])
			count++
		default:
			return invalidHosts
		}
		if set != nil {
			if err := set.readLine(line[:len(line)-1], true); err != nil {
				return err
			}
		}
	}
	if count != h.Count || fmt.Sprintf("%x", digest.Sum(nil)) != h.Sum {
		return invalidHosts
	}
	return nil
}

// The hard link exists only while publishing a new table. In the normal
// boot path one lstat suffices. Never resurrect an explicitly disabled list.
func recoverHosts(dir string) error {
	backup, active := dir+"/.previous", dir+"/active/block"
	st, err := os.Lstat(backup)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return restoreHostsErr
	}
	info, e := os.Lstat(active)
	if e != nil && !os.IsNotExist(e) || e == nil && !info.Mode().IsRegular() {
		return restoreHostsErr
	}
	if e == nil && intact(readHeader(active)) {
		return removeSetting(backup)
	}
	if e == nil && os.SameFile(st, info) {
		return restoreHostsErr
	}
	if _, err = os.Lstat(dir + "/disabled"); !os.IsNotExist(err) {
		if err == nil && e != nil {
			return removeSetting(backup)
		}
		return restoreHostsErr
	}
	if !intact(readHeader(backup)) || os.Rename(backup, active) != nil {
		return restoreHostsErr
	}
	if syncStoreDir(dir+"/active") != nil || syncStoreDir(dir) != nil {
		return dirSyncErr
	}
	return nil
}

func toggleHosts(dir string, enable bool, reload func() error) error {
	active, off := filepath.Join(dir, "active/block"), filepath.Join(dir, "disabled")
	old := hostStatus(dir)
	if old.Path == "" {
		return errors.New("尚未导入 Hosts 规则")
	}
	if enable && !intact(old) {
		return invalidHosts
	}
	if old.Enabled == enable {
		return nil
	}
	to := off
	if enable {
		to = active
	}
	if e := os.Rename(old.Path, to); e != nil {
		return e
	}
	// This rename crosses directories. Confirm both entries after a successful
	// reload or after restoring the original table.
	syncMove := func() error {
		if err := syncStoreDir(filepath.Dir(to)); err != nil {
			return err
		}
		return syncStoreDir(filepath.Dir(old.Path))
	}
	if e := reload(); e != nil {
		if os.Rename(to, old.Path) != nil || reload() != nil || syncMove() != nil {
			return restoreHostsErr
		}
		return e
	}
	return syncMove()
}

func readHosts(dir string, merge bool, in io.Reader) ([]string, stats, error) {
	set := newDomains(capacity().Hosts)
	if merge && (exists(dir+"/active/block") || exists(dir+"/disabled")) {
		if err := hostStatus(dir).scan(set); err != nil {
			return nil, stats{}, err
		}
	}
	return set.merge(in)
}

var restoreHostsErr = errors.New("DNS 重载或回滚异常，检查服务和规则文件")

func (p feedPlan) installHosts(dir string, old hostList, names []string, st stats, reload func() error) (stats, error) {
	o, err := old.custom()
	if err != nil {
		return st, err
	}
	return p.writeHosts(dir, old, names, st, o, reload)
}

func (p feedPlan) writeHosts(dir string, old hostList, names []string, st stats, o overrides, reload func() error) (stats, error) {
	if err := p.protectSources(names, o); err != nil {
		return st, err
	}
	active, off := filepath.Join(dir, "active/block"), filepath.Join(dir, "disabled")
	var e error
	h := sha256.New()
	extra, n := o.prefix()
	for line := range bytes.SplitAfterSeq(extra, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("0.0.0.0 ")) {
			line = line[8:]
		}
		h.Write(line)
	}
	st.Total = len(names) + n
	total := int64(128 + len(extra))
	var line [254]byte
	for _, d := range names {
		n := copy(line[:], d)
		line[n] = '\n'
		if _, covered := o[d]; covered {
			h.Write([]byte("# 0.0.0.0 "))
			total += 2
			st.Total--
		}
		h.Write(line[:n+1])
		total += int64(len(d) + 9)
	}
	if total > maxHosts || st.Total > capacity().Hosts {
		return st, errors.New("自定义及导入规则合计超过上限，保留原表")
	}
	sum := fmt.Sprintf("%x", h.Sum(nil))
	if sum == old.Sum && intact(old) {
		st.Unchanged = true
		if !old.Enabled {
			e = toggleHosts(dir, true, reload)
		}
		return st, e
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(dir, &fs) != nil || int64(fs.Bavail)*fs.Bsize < total+(6<<20) {
		return st, errors.New("存储空间不足，保留原表")
	}
	// Keep the previous inode outside the directory that dnsmasq reads until reload succeeds.
	backup := filepath.Join(dir, ".previous")
	os.Remove(backup)
	if old.Enabled {
		if e = os.Link(active, backup); e != nil {
			return st, e
		}
		if syncStoreDir(dir) != nil {
			return st, dirSyncErr
		}
	}
	cleanup := true
	defer func() {
		if cleanup && old.Enabled {
			_ = removeSetting(backup)
		}
	}()
	e = replace(dir, active, 0644, func(w io.Writer) error {
		b := bufio.NewWriterSize(w, 65536)
		fmt.Fprintf(b, "# AX %d %s\n", st.Total, sum)
		b.Write(extra)
		for _, d := range names {
			if _, covered := o[d]; covered {
				b.WriteString("# ")
			}
			b.WriteString("0.0.0.0 ")
			b.WriteString(d)
			b.WriteByte('\n')
		}
		return b.Flush()
	})
	if e != nil {
		return st, e
	}
	// Release the transient deduplication table before dnsmasq loads the new list.
	if st.Total >= 100000 {
		debug.FreeOSMemory()
	}
	if e = reload(); e != nil {
		if old.Enabled {
			if os.Rename(backup, active) != nil {
				cleanup = false
				return st, restoreHostsErr
			}
			if syncStoreDir(filepath.Dir(active)) != nil || syncStoreDir(dir) != nil {
				return st, restoreHostsErr
			}
		} else if os.Remove(active) != nil {
			return st, restoreHostsErr
		}
		if reload() != nil {
			return st, restoreHostsErr
		}
		return st, e
	}
	return st, removeSetting(off)
}
