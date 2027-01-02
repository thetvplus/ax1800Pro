package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// Keep the editor in the same atomic file as the effective table. dnsmasq
// ignores comments. Original matches stay commented so deleting an exception
// restores the imported domain without a download or a second copy on flash.
const maxCustom = 64 << 10
const maxOverrides = 2048

type overrides map[string]bool // true blocks the exact name, false exempts it

func parseOverrides(text string) (overrides, error) {
	o := overrides{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		d, allow := strings.CutPrefix(line, "!")
		d = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(d), "."))
		if !validName(d) {
			return nil, fmt.Errorf("第 %d 行无效，请填写域名或 !域名", i+1)
		}
		if block, ok := o[d]; ok && block == allow {
			return nil, fmt.Errorf("第 %d 行与前面的规则冲突", i+1)
		}
		o[d] = !allow
		if len(o) > maxOverrides {
			return nil, errors.New("自定义规则最多 2,048 条")
		}
	}
	return o, nil
}

func (o overrides) lines() []string {
	out := make([]string, 0, len(o))
	for d, block := range o {
		if !block {
			d = "!" + d
		}
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

func (o overrides) prefix() ([]byte, int) {
	var b bytes.Buffer
	n := 0
	for _, d := range o.lines() {
		if strings.HasPrefix(d, "!") {
			fmt.Fprintf(&b, "# %s\n", d)
		} else {
			fmt.Fprintf(&b, "0.0.0.0 %s #+\n", d)
			n++
		}
	}
	return b.Bytes(), n
}

func (h hostList) custom() (overrides, error) {
	if h.Path == "" {
		return nil, nil
	}
	f, err := os.Open(h.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	var b strings.Builder
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "# !"):
			b.WriteString(line[2:])
		case strings.HasPrefix(line, "0.0.0.0 ") && strings.HasSuffix(line, " #+"):
			b.WriteString(strings.TrimSuffix(line[8:], " #+"))
		default:
			return parseOverrides(b.String())
		}
		if b.Len() > maxCustom {
			return nil, errors.New("自定义规则过大")
		}
		b.WriteByte('\n')
	}
	if sc.Err() != nil {
		return nil, sc.Err()
	}
	return parseOverrides(b.String())
}

func (s feedStore) clearHosts(reload func() error) error {
	// The caller holds the configuration lock. Never delete the LAN record.
	if locked(s.run+"/feed.lock") || locked(s.run+"/import.lock") {
		return busyErr
	}
	// A failed cleanup after an earlier reload must not undo a later clear.
	if err := removeSetting(s.hosts + "/.previous"); err != nil {
		return err
	}
	var plan *feedPlan
	if exists(s.file()) {
		p, err := s.read()
		if err != nil {
			return err
		}
		plan = &p
	}
	h := hostStatus(s.hosts)
	if h.Path == "" {
		return nil
	}
	if h.Enabled {
		if err := toggleHosts(s.hosts, false, reload); err != nil {
			return err
		}
	}
	// Remove the previous snapshot from future merges as well. A plan
	// change invalidates workers that might have read the old base.
	if plan != nil {
		plan.Base, plan.AltBase = "", false
		plan.Counts = nil
		plan.Records = nil
		plan.Last = 0
		if err := saveJSON(s.file(), plan); err != nil {
			if h.Enabled && toggleHosts(s.hosts, true, reload) != nil {
				return restoreHostsErr
			}
			return err
		}
		os.Remove(s.state())
		s.removeBases()
	}
	if os.Remove(s.hosts+"/disabled") != nil {
		if h.Enabled && toggleHosts(s.hosts, true, reload) != nil {
			return restoreHostsErr
		}
		return diskErr
	}
	return syncStoreDir(s.hosts)
}

func (s feedStore) saveCustom(body io.Reader, reload func() error) error {
	// Require a complete JSON string, including for an intentional empty edit.
	b, err := bounded(body, 2*maxCustom+2)
	var text string
	if err != nil || b[0] != '"' || json.Unmarshal(b, &text) != nil || len(text) > maxCustom {
		return errors.New("自定义规则未收到或超过 64 KiB")
	}
	o, err := parseOverrides(text)
	if err != nil {
		return err
	}
	old := hostStatus(s.hosts)
	if old.Path != "" && !old.Enabled {
		return errors.New("请先启用过滤再编辑自定义规则")
	}
	if available() < 144 {
		return errors.New("可用内存低于 144 MiB，暂不能编辑大表")
	}
	set := newDomains(capacity().Hosts)
	if old.Path != "" {
		if err = old.scan(set); err != nil {
			return err
		}
	}
	if len(set.names) == 0 && len(o) == 0 && !exists(s.file()) {
		return s.clearHosts(reload)
	}
	var p feedPlan
	if exists(s.file()) {
		p, err = s.read()
		if err != nil {
			return err
		}
	}
	_, err = p.writeHosts(s.hosts, old, set.sorted(), set.stats, o, reload)
	return err
}
