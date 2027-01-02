package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// A YAML subscription can expand when encoded as JSON. Bound reads even for
// files recovered from a damaged overlay. Never truncate a profile to fit.
const maxProfile = 4 << 20

var (
	diskErr    = errors.New("写入失败，检查存储空间和文件系统")
	dirSyncErr = errors.New("目录已变更，但无法确认落盘，请检查存储并核对设置")
	profileErr = errors.New("代理配置损坏或不兼容，需回滚或重新导入")
)

// Sync only the directory affected by a persistent setting change. A global
// sync would also stall unrelated uploads and the system's background work.
func syncStoreDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return dirSyncErr
	}
	err = dir.Sync()
	if dir.Close() != nil || err != nil {
		return dirSyncErr
	}
	return nil
}

func removeSetting(path string) error {
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return diskErr
	}
	return syncStoreDir(filepath.Dir(path))
}

type stagedFile struct {
	name  string
	inRAM bool
}

func (tmp *stagedFile) discard() {
	if tmp.name != "" {
		_ = os.Remove(tmp.name)
	}
}

func stageFile(dir string, mode os.FileMode, write func(io.Writer) error) (stagedFile, error) {
	f, err := os.CreateTemp(dir, ".ax-")
	if err != nil {
		return stagedFile{}, diskErr
	}
	// Runtime snapshots still require atomic publication, but tmpfs has
	// nothing to flush. Verify the actual descriptor, never just the path.
	const tmpfsMagic = 0x01021994
	var fs syscall.Statfs_t
	tmp := stagedFile{name: f.Name()}
	tmp.inRAM = dir == run && syscall.Fstatfs(int(f.Fd()), &fs) == nil && fs.Type == tmpfsMagic
	failed := write(f) != nil || f.Chmod(mode) != nil || !tmp.inRAM && f.Sync() != nil
	if f.Close() != nil || failed {
		tmp.discard()
		return stagedFile{}, diskErr
	}
	return tmp, nil
}

func (tmp *stagedFile) publish(path string) error {
	if os.Rename(tmp.name, path) != nil {
		return diskErr
	}
	tmp.name = ""
	// Rename is the commit point. A failed directory flush must not make
	// callers roll back live services or unlink a newly referenced base.
	if !tmp.inRAM && syncStoreDir(filepath.Dir(path)) != nil {
		_ = command(2, "logger", "-p", "user.err", "-t", "axctl", "Directory sync failed after rename; check storage")
	}
	return nil
}

func replace(dir, path string, mode os.FileMode, write func(io.Writer) error) error {
	tmp, err := stageFile(dir, mode, write)
	if err != nil {
		return err
	}
	defer tmp.discard()
	return tmp.publish(path)
}
func save(path string, b []byte) error {
	return replace(filepath.Dir(path), path, 0600, func(w io.Writer) error { _, err := w.Write(b); return err })
}
func saveJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return errors.New("序列化失败，检查参数格式和数值")
	}
	return save(path, b)
}

// Saved rules have already passed normalization. In particular a short
// GEOSITE or GEOIP entry must never reach the generator during boot.
func validRules(lines []string) bool {
	if len(lines) > maxRules {
		return false
	}
	size := 0
	for i, line := range lines {
		normalized, _ := normalize(line, nil)
		if normalized == "" || normalized != line || strings.HasPrefix(line, "MATCH,") != (i == len(lines)-1) {
			return false
		}
		size += len(line) + 1
	}
	return size <= maxRuleBytes
}

func (p profile) valid() bool {
	a := p.plan()
	if !p.DNS.valid() || len(p.Nodes) > maxNodes || !a.valid(len(p.Nodes)) || (a.Auto && len(a.Order) != len(p.Nodes)) || a.Order[0] != p.Selected ||
		len(p.Routes.active()) == 0 || !validRules(p.Routes.Custom) || !validRules(p.Routes.Imported) {
		return false
	}
	seen := make(map[string]bool, len(p.Nodes))
	for _, n := range p.Nodes {
		clean, ok := sanitize(n)
		if !ok || len(clean) != len(n) {
			return false
		}
		name := clean["name"].(string)
		if seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func load(path string) (profile, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) && filepath.Base(path) == "current.json" {
		return profile{}, nil
	}
	if err != nil {
		return profile{}, profileErr
	}
	defer f.Close()
	b, err := bounded(f, maxProfile)
	var p profile
	if err != nil || json.Unmarshal(b, &p) != nil || !p.valid() {
		return profile{}, profileErr
	}
	return p, nil
}

func encodeProfile(p profile) ([]byte, error) {
	if !p.valid() {
		return nil, profileErr
	}
	b, err := json.Marshal(p)
	if err != nil || len(b) > maxProfile {
		return nil, profileErr
	}
	return b, nil
}

func sameProfile(a, b profile) bool {
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	return err == nil && bytes.Equal(ab, bb)
}

// Unused nodes and inactive rules are persisted but must not tear down
// in-flight connections. Compare the normalized runtime, not array indices.
func sameRouting(a, b profile) bool {
	// Custom rules may omit the built-in sniffer and download DNS policy.
	return a.DNS == b.DNS && a.Routes.mainland() == b.Routes.mainland() && slices.Equal(a.Routes.active(), b.Routes.active())
}

func sameForwarding(a, b profile) bool {
	if a.Enabled != b.Enabled {
		return false
	}
	if !a.Enabled {
		return true
	}
	x, y := a.plan(), b.plan()
	if len(x.Order) != len(y.Order) || !sameRouting(a, b) {
		return false
	}
	for i, j := range x.Order {
		m, err := json.Marshal(a.Nodes[j])
		if err != nil {
			return false
		}
		n, err := json.Marshal(b.Nodes[y.Order[i]])
		if err != nil || !bytes.Equal(m, n) {
			return false
		}
	}
	return true
}

func sameRuntime(a, b profile) bool {
	if !sameForwarding(a, b) {
		return false
	}
	x, y := a.plan(), b.plan()
	if !a.Enabled || len(x.Order) < 2 {
		return true
	}
	return x.Auto == y.Auto && x.Minutes == y.Minutes && x.MaxMS == y.MaxMS && x.From == y.From && x.To == y.To &&
		x.Target == y.Target && x.TimedOnly == y.TimedOnly
}

func stageProfile(dir string, p profile) (stagedFile, error) {
	b, err := encodeProfile(p)
	if err != nil {
		return stagedFile{}, err
	}
	return stageFile(dir, 0600, func(w io.Writer) error { _, err := w.Write(b); return err })
}

// A failed atomic monitor-file replacement leaves the original alias map
// active. Applying an inverse permutation in that state would corrupt it.
type unchangedRuntime struct{ error }

func update(old, next profile, store string, applyFn func(profile, profile) error) error {
	if sameProfile(old, next) {
		return nil
	}
	// Reserve and sync both files before changing the network. The old profile
	// stays authoritative until the replacement service has become ready.
	candidate, err := stageProfile(store, next)
	if err != nil {
		return err
	}
	defer candidate.discard()
	var backup stagedFile
	if len(old.Nodes) > 0 {
		backup, err = stageProfile(store, old)
		if err != nil {
			return err
		}
		defer backup.discard()
	}
	changed := !sameRuntime(old, next)
	rollback := func(cause error) error {
		if !changed {
			return cause
		}
		if applyFn(next, old) != nil {
			return errors.New("配置应用及回滚失败，通过 LAN 管理并停用代理")
		}
		return fmt.Errorf("%w，已恢复原配置", cause)
	}
	if changed {
		if err = applyFn(old, next); err != nil {
			if unmodified, ok := err.(unchangedRuntime); ok {
				return unmodified.error
			}
			return rollback(err)
		}
	}
	if backup.name != "" {
		if err = backup.publish(filepath.Join(store, "previous.json")); err != nil {
			return rollback(err)
		}
	}
	if err = candidate.publish(filepath.Join(store, "current.json")); err != nil {
		return rollback(err)
	}
	return nil
}
