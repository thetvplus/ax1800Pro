package main

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	clashAgent = "clash-verge/v2.4.5 (compatible; ax1800Pro; mihomo/1.19.36)"
	coreAgent  = "clash.meta/1.19.36"
)

// Keep this separate from the runtime and its rollback copy. Removing a
// subscription must not remove nodes, and restoring nodes must not restore a URL.
type nodeSubscription struct {
	URL   string
	Days  int
	Last  int64
	Count int
}

type nodeStore struct{ data, run string }

var subscriptions = nodeStore{data, run}

func (s nodeStore) file() string  { return s.data + "/subscription.json" }
func (s nodeStore) state() string { return s.run + "/nodes-attempt.json" }
func (s nodeStore) job() string   { return s.run + "/nodes.lock" }

func (s nodeStore) read() (nodeSubscription, error) {
	var p nodeSubscription
	f, err := os.Open(s.file())
	if err == nil {
		defer f.Close()
		b, err := bounded(f, 32<<10)
		if err == nil && json.Unmarshal(b, &p) == nil && validSource(p.URL) && p.Days >= 0 && p.Days <= 14 && p.Count >= 0 && p.Count <= maxNodes {
			return p, nil
		}
	}
	return nodeSubscription{}, errors.New("节点订阅配置异常，请移除后重新保存")
}
func (s nodeStore) configure(raw string, days int) error {
	var p nodeSubscription
	if exists(s.file()) {
		old, err := s.read()
		if err != nil {
			return err
		}
		if raw == "" || raw == old.URL {
			if old.Days == days {
				return nil
			}
			p = old
		}
	}
	if raw != "" {
		p.URL = raw
	}
	if days < 0 || days > 14 || !validSource(p.URL) {
		return errors.New("节点订阅需使用公网 HTTPS URL，周期 0–14 天")
	}
	p.Days = days
	if err := saveJSON(s.file(), p); err != nil {
		return err
	}
	os.Remove(s.state())
	return nil
}
func (s nodeStore) stop() error {
	if err := removeSetting(s.file()); err != nil {
		return err
	}
	os.Remove(s.state())
	return nil
}
func (p nodeSubscription) next(a attempt) int64 {
	return nextRefresh(p.Days, p.Last, a)
}
func (s nodeStore) deadline(a attempt) (int64, error) {
	p, err := s.read()
	if err != nil || p.Days == 0 {
		return math.MaxInt64, err
	}
	return p.next(a), nil
}
func (s nodeStore) due(now int64) bool {
	return refreshDue(nil, now, s.file(), s.state(), s.deadline)
}
func (s nodeStore) info() node {
	if !exists(s.file()) {
		return node{"enabled": false, "days": 0}
	}
	p, err := s.read()
	if err != nil {
		return node{"enabled": true, "error": err.Error()}
	}
	u, _ := url.Parse(p.URL)
	a := readAttempt(s.state(), s.file())
	return node{"enabled": true, "host": u.Hostname(), "days": p.Days, "last": p.Last, "next": p.next(a),
		"error": a.Problem, "busy": locked(s.job()), "version": revisionOf(s.file())}
}

func changeSubscription(r request) error {
	before, _ := subscriptions.read()
	if r.Op == "nodes-stop" {
		if err := subscriptions.stop(); err != nil {
			return err
		}
	} else {
		var edit struct{ Days *int }
		if json.Unmarshal([]byte(r.Plan), &edit) != nil || edit.Days == nil {
			return errors.New("缺少节点更新周期")
		}
		if err := subscriptions.configure(strings.TrimSpace(r.URL), *edit.Days); err != nil {
			return err
		}
	}
	after, _ := subscriptions.read()
	if before.Days > 0 && after.Days == 0 {
		if command(8, "/etc/init.d/axclock", "restart") != nil {
			return errors.New("设置已保存，调度服务重启失败")
		}
	} else if after.Days > 0 && command(8, "/etc/init.d/axclock", "start") != nil {
		return errors.New("设置已保存，调度服务启动失败")
	}
	return nil
}

// Manual requests carry a page revision. An empty revision is reserved for
// the clock, which must check the saved interval again before any network I/O.
func (s nodeStore) refresh(expected string, fetcher fetchList, commit func(profile, profile) error) (int, error) {
	job, err := tryLock(s.job())
	if err != nil {
		return 0, err
	}
	defer job.Close()
	stamp, path := revisionOf(s.file()), s.data+"/current.json"
	version := revisionOf(path)
	p, err := s.read()
	if err != nil {
		return 0, err
	}
	if expected == "" {
		if p.Days == 0 || !s.due(time.Now().Unix()) {
			return 0, nil
		}
	} else if expected != revision() {
		return 0, staleErr
	}
	fail := func(cause error) (int, error) {
		if revisionOf(s.file()) == stamp {
			a := attempt{Version: stamp, Problem: cause.Error()}
			if p.Days > 0 {
				a.Retry = time.Now().Add(6 * time.Hour).Unix()
			}
			if saveJSON(s.state(), a) != nil {
				return 0, diskErr
			}
		}
		return 0, cause
	}
	if available() < 96 {
		return fail(errors.New("可用内存低于 96 MiB，节点刷新延后"))
	}
	if stamp != revisionOf(s.file()) {
		return 0, staleErr
	}
	body, err := fetcher(p.URL)
	if err != nil {
		// Only forward messages from the local classifier. Transport errors
		// can contain the full URL, including credentials in the path.
		var safe *downloadProblem
		if errors.As(err, &safe) {
			return fail(safe)
		}
		return fail(errors.New("节点订阅下载失败，检查网页激活状态、上联和证书"))
	}
	b, err := bounded(body, maxYAML)
	if body.Close() != nil || err != nil {
		return fail(errors.New("节点订阅为空、下载中断或超过 1 MiB"))
	}
	// Slow HTTPS transfers never hold the configuration lock. A removed URL,
	// replacement profile, rollback or concurrent edit takes precedence.
	lock, err := tryLock(s.run + "/lock")
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	if stamp != revisionOf(s.file()) || version != revisionOf(path) {
		return 0, staleErr
	}
	old, err := load(path)
	if err != nil {
		return fail(err)
	}
	next, skipped, err := importProfile(old, b)
	if err != nil {
		return fail(err)
	}
	if p.Count >= 4 && len(next.Nodes)*2 < p.Count {
		return fail(errors.New("可用节点减少超过一半，已保留原配置，确认后可单次导入"))
	}
	if err = commit(old, next); err != nil {
		return fail(err)
	}
	p.Last, p.Count = time.Now().Unix(), len(next.Nodes)
	if saveJSON(s.file(), p) != nil {
		return fail(errors.New("节点已更新，刷新时间写入失败"))
	}
	os.Remove(s.state())
	return skipped, nil
}
func refreshSubscription(expected string) (int, error) {
	return subscriptions.refresh(expected,
		func(raw string) (io.ReadCloser, error) { return fetch(raw, clashAgent) },
		func(old, next profile) error { return commitProfile(old, next, false) })
}
