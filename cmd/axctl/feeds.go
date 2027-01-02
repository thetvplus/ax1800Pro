package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	maxFeeds       = 64
	maxSourceBytes = 32 << 10
	maxFeedBody    = 256 << 10 // also covers JSON escaping of a full set of URLs
	maxBatchBytes  = 64 << 20  // decompressed, still 32 MiB per input and output table
)

// Never pass URLs to a command or return them in general status/errors.
// Only the root-only Hosts view requests links, separately from status.
type feedRecord struct {
	Problem string `json:",omitempty"`
	Updated int64
	Bytes   int64
	Added   int
}

type feedPlan struct {
	Days     int
	URLs     []string
	Base     string
	AltBase  bool `json:",omitempty"`
	Last     int64
	Counts   []int
	Disabled []bool
	Records  []feedRecord
}

func (p feedPlan) disabled(i int) bool {
	return i < len(p.Disabled) && p.Disabled[i]
}

// Check the sorted output before publishing, without DNS lookups, a second
// index or silently exempting domains from the user's blocking policy.
func (p feedPlan) protectSources(names []string, o overrides) error {
	for i, raw := range p.URLs {
		if p.disabled(i) {
			continue
		}
		u, _ := url.Parse(raw)
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		block, explicit := o[host]
		if !explicit {
			_, block = slices.BinarySearch(names, host)
		}
		if block {
			return fmt.Errorf("新规则会屏蔽来源 %d 的下载域名 %s，已保留旧表。请调整来源或在自定义规则中放行该域名", i+1, host)
		}
	}
	return nil
}

// Compare validated HTTPS addresses without rewriting a signed request.
// Path case, escapes, trailing slash and raw query are significant.
func feedKey(raw string) string {
	_, host, _ := strings.Cut(raw, "://")
	target := ""
	if i := strings.IndexAny(host, "/?"); i >= 0 {
		host, target = host[:i], host[i:]
	}
	if !strings.HasPrefix(target, "/") {
		target = "/" + target
	}
	return strings.TrimSuffix(strings.ToLower(host), ":443") + target
}

func (p feedPlan) valid() bool {
	if p.Days < 1 || p.Days > 14 || len(p.URLs) < 1 || len(p.URLs) > maxFeeds {
		return false
	}
	if len(p.Disabled) > 0 && (len(p.Disabled) != len(p.URLs) || !slices.Contains(p.Disabled, false)) {
		return false
	}
	size := 0
	for i, raw := range p.URLs {
		size += len(raw)
		if size > maxSourceBytes || !validSource(raw) || slices.Contains(p.URLs[:i], raw) {
			return false
		}
	}
	return true
}

// Failures and manual requests are transient. Keep the last completed update
// across boots, even when the table was already up to date.
type attempt struct {
	Issues  []string `json:",omitempty"`
	Version string
	Force   bool
	Retry   int64
	Problem string
	At      int64
}

func (p feedPlan) next(a attempt) int64 {
	next := nextRefresh(p.Days, p.Last, a)
	// Only a complete set of missing files warrants the longer wait.
	// Keep transient failures, untried sources and manual refreshes responsive.
	if a.Force || a.At <= 0 || a.Retry == 0 || len(a.Issues) != len(p.URLs) || len(p.URLs) == 0 {
		return next
	}
	for i, issue := range a.Issues {
		if !p.disabled(i) && !strings.HasSuffix(issue, "HTTP 404") {
			return next
		}
	}
	return max(next, a.At+int64(p.Days)*86400)
}

func nextRefresh(days int, last int64, a attempt) int64 {
	if days == 0 {
		return 0
	}
	if a.Force {
		return 0
	}
	if a.Retry != 0 {
		return a.Retry
	}
	if last == 0 {
		return 0
	}
	return last + int64(days)*86400
}

type feedStore struct{ data, hosts, run string }

type feedProgress struct {
	Version string
	Index   int
}

func (s feedStore) progress() string { return s.run + "/feed-progress.json" }

var feeds = feedStore{data: data, hosts: hostsDir, run: run}

func (s feedStore) file() string  { return s.data + "/feeds.json" }
func (s feedStore) base() string  { return s.hosts + "/fixed" }
func (s feedStore) state() string { return s.run + "/feed-attempt.json" }
func (s feedStore) paused() bool  { return exists(s.hosts + "/disabled") }
func (s feedStore) read() (feedPlan, error) {
	var p feedPlan
	f, err := os.Open(s.file())
	if err == nil {
		defer f.Close()
		b, err := bounded(f, maxFeedBody)
		if err == nil && json.Unmarshal(b, &p) == nil && p.valid() {
			return p, nil
		}
	}
	return feedPlan{}, errors.New("订阅配置异常，需移除后重新添加")
}
func (s feedStore) attempt() attempt { return readAttempt(s.state(), s.file()) }
func readAttempt(state, file string) attempt {
	b, _ := os.ReadFile(state)
	var a attempt
	if json.Unmarshal(b, &a) != nil || a.Version != revisionOf(file) {
		return attempt{}
	}
	return a
}
func (s feedStore) deadline(a attempt) (int64, error) {
	p, err := s.read()
	if err != nil {
		return 0, err
	}
	return p.next(a), nil
}
func (s feedStore) due(now int64) bool {
	return !s.paused() && refreshDue(nil, now, s.file(), s.state(), s.deadline)
}
func (s feedStore) info() node {
	if !exists(s.file()) {
		return node{"enabled": false, "days": 1}
	}
	p, err := s.read()
	if err != nil {
		return node{"enabled": true, "days": 1, "error": err.Error()}
	}
	labels := make([]string, len(p.URLs))
	for i, raw := range p.URLs {
		u, _ := url.Parse(raw)
		labels[i] = u.Hostname()
	}
	a := s.attempt()
	// Counters are for health checks. Keep a separate one-based source
	// index for the UI, including errors reported before a record exists.
	var failed, failedIndex int
	fmt.Sscanf(a.Problem, "源 %d", &failedIndex)
	for i := range p.URLs {
		if p.disabled(i) {
			continue
		}
		problem := i+1 == failedIndex
		if a.Problem != "" {
			problem = problem || i < len(a.Issues) && a.Issues[i] != ""
		} else if p.Last > 0 {
			problem = i < len(p.Records) && p.Records[i].Problem != ""
		}
		if problem {
			failed++
			if failedIndex == 0 {
				failedIndex = i + 1
			}
		}
	}
	busy, paused, version := locked(s.run+"/feed.lock"), s.paused(), revisionOf(s.file())
	current := 0
	if busy {
		var progress feedProgress
		if b, e := os.ReadFile(s.progress()); e == nil && json.Unmarshal(b, &progress) == nil &&
			progress.Version == version && progress.Index > 0 && progress.Index <= len(p.URLs) {
			current = progress.Index
		}
	}
	return node{"issues": a.Issues, "enabled": true, "paused": paused, "days": p.Days, "fixed": p.Base != "", "sources": labels, "last": p.Last, "version": version,
		"records": p.Records, "counts": p.Counts, "disabled": p.Disabled, "failed": failed, "failedIndex": failedIndex,
		"partial": failed != 0 && a.Problem == "", "attempt": a.At,
		"queued": !paused && !busy && (a.Force || p.Last == 0 && a.Retry == 0),
		"next":   p.next(a), "error": a.Problem, "busy": busy, "current": current}
}

// Only show public repository files by default. Query strings, signed paths
// and arbitrary subscription endpoints require an explicit per-row reveal.
var publicList = regexp.MustCompile(`^https://(?:(?:[a-z0-9-]+\.jsdelivr\.net/gh/|raw\.githubusercontent\.com/)[a-zA-Z0-9._-]+/[a-zA-Z0-9._@-]+/(?:[a-zA-Z0-9._-]+/)*|github\.com/[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+/releases/download/[a-zA-Z0-9._-]+/)[a-zA-Z0-9.'_\-]+\.(txt|list|hosts|conf)$`)

func (s feedStore) links(index *int) (node, error) {
	p, e := s.read()
	if e != nil {
		return nil, e
	}
	if index != nil {
		if *index < 0 || *index >= len(p.URLs) {
			return nil, staleErr
		}
		return node{"link": p.URLs[*index]}, nil
	}
	display := make([]string, len(p.URLs))
	for i, u := range p.URLs {
		if publicList.MatchString(u) {
			display[i] = u
		}
	}
	return node{"links": display, "version": revisionOf(s.file())}, nil
}

// Capture the manual table once. Never use the last combined result as the
// next input, otherwise rules withdrawn by a publisher would live forever.
func (s feedStore) configureSources(days int, urls []string, keep bool, disabled []bool) error {
	var p feedPlan
	existing := exists(s.file())
	if existing {
		var err error
		p, err = s.read()
		if err != nil {
			return err
		}
	}
	if len(urls) == 0 {
		urls = p.URLs
	}
	// Check new plans here, not in read(). Older plans may contain two
	// spellings of the same link and must remain editable after upgrade.
	if !slices.Equal(urls, p.URLs) {
		seen := make(map[string]int, len(urls))
		for i, raw := range urls {
			if !validSource(raw) {
				return fmt.Errorf("来源 %d 需要有效的公网 HTTPS 地址", i+1)
			}
			key := feedKey(raw)
			if j := seen[key]; j != 0 {
				return fmt.Errorf("来源 %d 与来源 %d 地址重复", i+1, j)
			}
			seen[key] = i + 1
		}
		// Preserve the original URL, counts and shrink guard on a cosmetic edit.
		for _, old := range p.URLs {
			if j := seen[feedKey(old)]; j != 0 && !slices.Contains(p.URLs, urls[j-1]) {
				urls[j-1] = old
			}
		}
	}
	if len(p.Disabled) == 0 {
		p.Disabled = make([]bool, len(p.URLs))
	}
	if disabled == nil {
		disabled = make([]bool, len(urls))
		for i, u := range urls {
			if j := slices.Index(p.URLs, u); j >= 0 {
				disabled[i] = p.disabled(j)
			}
		}
	}
	changed := !slices.Equal(urls, p.URLs) || !slices.Equal(disabled, p.Disabled)
	if existing && days == p.Days && !changed {
		return nil
	}
	p.Days = days
	if changed {
		// Retaining a source must also retain its shrink protection.
		counts := make([]int, len(urls))
		records := make([]feedRecord, len(urls))
		for i, raw := range urls {
			if old := slices.Index(p.URLs, raw); old >= 0 && old < len(p.Counts) {
				counts[i] = p.Counts[old]
				if old < len(p.Records) {
					records[i] = p.Records[old]
				} else {
					records[i].Updated = p.Last
				}
			}
		}
		p.URLs, p.Last, p.Counts = urls, 0, counts
		p.Records = records
	}
	p.Disabled = disabled
	if !p.valid() {
		return fmt.Errorf("更新周期 1–14 天，最多 %d 个不同的公网 HTTPS 源，URL 合计上限 %d KiB", maxFeeds, maxSourceBytes>>10)
	}
	if !existing && keep {
		h := hostStatus(s.hosts)
		if h.Path != "" {
			if !intact(h) {
				return errors.New("本地规则校验失败，无法作为固定底表")
			}
			if err := linkBase(h.Path, s.base()); err != nil {
				return err
			}
			p.Base = h.Sum
		} else if exists(s.hosts+"/active/block") || s.paused() {
			return errors.New("本地规则损坏，需整表替换")
		}
	}
	if err := saveJSON(s.file(), p); err != nil {
		if !existing {
			os.Remove(s.base())
		}
		return err
	}
	os.Remove(s.state())
	return nil
}
func (s feedStore) pinned(p feedPlan) string {
	if p.AltBase {
		return s.base() + ".alt"
	}
	return s.base()
}

func (s feedStore) removeBases() {
	os.Remove(s.base())
	os.Remove(s.base() + ".alt")
}

// The plan must never reference a new hard link before it is durable.
func linkBase(source, dest string) error {
	os.Remove(dest)
	if os.Link(source, dest) != nil {
		return diskErr
	}
	if err := syncStoreDir(filepath.Dir(dest)); err != nil {
		os.Remove(dest)
		return err
	}
	return nil
}

// Called with both locks held. Publish the new complete local table through
// the inactive link, then atomically select it in the plan. Never overwrite
// the previous base if reload or publishing fails.
func (s feedStore) installImport(d importData, reload func() error) (stats, error) {
	old := hostStatus(s.hosts)
	if !exists(s.file()) {
		return feedPlan{}.installHosts(s.hosts, old, d.names, d.stats, reload)
	}
	p, err := s.read()
	if err != nil {
		return d.stats, err
	}
	pin := func() error {
		h := hostStatus(s.hosts)
		if !h.Enabled {
			return diskErr
		}
		prev := s.pinned(p)
		// The active table was already verified by installHosts. An identical
		// pinned inode needs no relink, plan rewrite or retry rescheduling.
		if p.Base == h.Sum {
			base, baseErr := os.Lstat(prev)
			active, activeErr := os.Lstat(h.Path)
			if baseErr == nil && activeErr == nil && os.SameFile(base, active) {
				return nil
			}
		}
		a := s.attempt()
		p.Base, p.AltBase = h.Sum, !p.AltBase
		path := s.pinned(p)
		if err := linkBase(h.Path, path); err != nil {
			return err
		}
		if e := saveJSON(s.file(), p); e != nil {
			os.Remove(path)
			return e
		}
		os.Remove(prev)
		// Keep pending requests and the existing failure backoff. A local
		// upload should not trigger a new download of unavailable URLs.
		if a.Version != "" {
			a.Version = revisionOf(s.file())
			_ = saveJSON(s.state(), a)
		}
		return nil
	}
	tried := false
	st, err := p.installHosts(s.hosts, old, d.names, d.stats, func() error {
		if tried {
			return reload() // rollback
		}
		tried = true
		if err := reload(); err != nil {
			return err
		}
		return pin()
	})
	if err == nil && !tried {
		err = pin() // identical active table, no DNS reload needed
	}
	return st, err
}

func (s feedStore) stop() error {
	if err := removeSetting(s.file()); err != nil {
		return err
	}
	s.removeBases()
	os.Remove(s.state())
	return nil
}
func (s feedStore) queue() error {
	if _, err := s.read(); err != nil {
		return err
	}
	if s.paused() {
		return errors.New("Hosts 过滤已停用")
	}
	if locked(s.run + "/feed.lock") {
		return errors.New("订阅任务执行中")
	}
	return saveJSON(s.state(), attempt{Version: revisionOf(s.file()), Force: true})
}

var errSuperseded = errors.New("订阅已暂停或变更")

type fetchList func(string) (io.ReadCloser, error)

func (s feedStore) collect(p feedPlan, fetcher fetchList, stamp string) (*domainSet, []int, error) {
	defer os.Remove(s.progress())
	set := newDomains(capacity().Hosts)
	if p.Base != "" {
		h := readHeader(s.pinned(p))
		if h.Sum != p.Base || h.scan(set) != nil {
			return nil, nil, errors.New("固定底表不完整")
		}
	}
	counts := make([]int, len(p.URLs))
	left := int64(maxBatchBytes) + 1
	var first error
	success := false
	seen := make(map[string]int, len(p.URLs))
	for i, raw := range p.URLs {
		if p.disabled(i) {
			if i < len(p.Counts) {
				counts[i] = p.Counts[i]
			}
			continue
		}
		// Stop issuing requests as soon as a plan is paused, removed or superseded.
		if s.paused() || revisionOf(s.file()) != stamp {
			return nil, nil, errSuperseded
		}
		// Old plans can contain equivalent URLs. Only fetch the first active one.
		key := feedKey(raw)
		if j, ok := seen[key]; ok {
			if i < len(p.Records) {
				p.Records[i] = feedRecord{Problem: fmt.Sprintf("地址与来源 %d 重复，已跳过", j+1)}
			}
			continue
		}
		seen[key] = i
		// Best effort, only in tmpfs. Never include the address in progress.
		_ = saveJSON(s.progress(), feedProgress{Version: stamp, Index: i + 1})
		before, added, remaining := set.Raw, set.Added, left
		body, err := fetcher(raw)
		if err != nil {
			var safe *downloadProblem
			if !errors.As(err, &safe) {
				err = errors.New("下载失败，检查上联和 TLS 证书")
			}
		} else {
			r := &io.LimitedReader{R: body, N: left}
			in := bufio.NewReader(r)
			sample, _ := in.Peek(2048)
			if dnsConfig(sample) {
				err = errors.New("这是 DNS 上游配置，不能用作 Hosts 屏蔽表")
			} else {
				err = set.read(in, false)
			}
			closeErr := body.Close()
			left = r.N
			if left == 0 || closeErr != nil {
				return nil, nil, fmt.Errorf("源 %d 下载中断或来源合计超过 %d MiB", i+1, maxBatchBytes>>20)
			}
			if err == nil && set.Raw == before {
				err = errors.New("没有屏蔽域名，仅支持纯域名或指向 0.0.0.0、127.0.0.1、::、::1 的 Hosts")
			}
		}
		if err != nil {
			// A new source with no results cannot invalidate other publishers.
			// Never commit a partial stream or lose previously accepted records.
			if i < len(p.Records) {
				p.Records[i].Problem = err.Error()
			}
			problem := fmt.Errorf("源 %d %w", i+1, err)
			if set.Raw != before || i < len(p.Counts) && p.Counts[i] > 0 {
				return nil, nil, problem
			}
			if first == nil {
				first = problem
			}
			continue
		}
		success = true
		n := set.Raw - before
		if i < len(p.Counts) && p.Counts[i] >= 1000 && n*2 < p.Counts[i] {
			return nil, nil, fmt.Errorf("源 %d 有效条目降幅超过 50%%，已拒绝更新", i+1)
		}
		counts[i] = n
		if i < len(p.Records) {
			p.Records[i] = feedRecord{Bytes: remaining - left, Added: set.Added - added, Updated: time.Now().Unix()}
		}
	}
	if !success && first != nil {
		return nil, nil, first
	}
	return set, counts, nil
}

// Network I/O and sorting run in a low-priority, short-lived process outside
// the configuration lock. Only a still-current, complete batch may commit.
func (s feedStore) refresh(fetcher fetchList, reload func() error) error {
	job, err := tryLock(s.run + "/feed.lock")
	if err != nil {
		return err
	}
	defer job.Close()
	if !s.due(time.Now().Unix()) {
		return nil
	}
	stamp := revisionOf(s.file())
	p, err := s.read()
	if err != nil {
		return err
	}
	fail := func(cause error, delay time.Duration) error {
		if revisionOf(s.file()) == stamp {
			issues := make([]string, len(p.Records))
			for i, r := range p.Records {
				issues[i] = r.Problem
			}
			if e := saveJSON(s.state(), attempt{Issues: issues, Version: stamp, At: time.Now().Unix(), Retry: time.Now().Add(delay).Unix(), Problem: cause.Error()}); e != nil {
				return e
			}
		}
		return cause
	}
	if available() < 144 {
		return fail(errors.New("可用内存低于 144 MiB，更新延后"), time.Hour)
	}
	records := make([]feedRecord, len(p.URLs))
	copy(records, p.Records)
	// A failed batch may stop before visiting the rest. Never attribute
	// an older 404 to an unvisited source in this attempt.
	for i := range records {
		if !p.disabled(i) {
			records[i].Problem = ""
		}
	}
	p.Records = records
	set, counts, err := s.collect(p, fetcher, stamp)
	if errors.Is(err, errSuperseded) {
		return nil
	}
	if err != nil {
		return fail(err, 6*time.Hour)
	}
	names := set.sorted()
	lock, err := tryLock(s.run + "/lock")
	if err != nil {
		return fail(errors.New("配置锁被占用，更新延后"), 15*time.Minute)
	}
	defer lock.Close()
	if revisionOf(s.file()) != stamp || s.paused() {
		return nil
	}
	if available() < 80 {
		return fail(errors.New("可用内存低于 80 MiB，加载延后"), time.Hour)
	}
	if _, err = p.installHosts(s.hosts, hostStatus(s.hosts), names, set.stats, reload); err != nil {
		return fail(err, 6*time.Hour)
	}
	p.Last, p.Counts = time.Now().Unix(), counts
	if err = saveJSON(s.file(), p); err != nil {
		return fail(errors.New("规则已生效，更新时间写入失败"), 6*time.Hour)
	}
	os.Remove(s.state())
	return nil
}

func runFeeds() error {
	syscall.Setpriority(syscall.PRIO_PROCESS, 0, 10)
	return feeds.refresh(func(raw string) (io.ReadCloser, error) { return fetch(raw, hostsAgent) }, reloadDNS)
}

type feedEdit struct {
	Days        int
	URLs        []string
	Keep        bool
	Retain      []int // nil = legacy replace-all API, empty list = keep no existing source
	Disabled    []bool
	Deduplicate bool
	Replaced    int // leading URLs are edits to existing rows, not additions
}

func (s feedStore) edit(r request, body io.Reader) error {
	b := []byte(r.Plan)
	if len(b) == 0 {
		var err error
		b, err = bounded(body, maxFeedBody)
		if err != nil {
			return err
		}
	}
	var edit feedEdit
	if json.Unmarshal(b, &edit) != nil || len(edit.Retain) > maxFeeds || len(edit.URLs) > 2*maxFeeds ||
		edit.Replaced < 0 || edit.Replaced > len(edit.URLs) || edit.Replaced+len(edit.Retain) > maxFeeds {
		return errors.New("订阅参数无效或来源过多")
	}
	if edit.Retain != nil {
		if len(edit.Retain)+len(edit.URLs) == 0 {
			return errors.New("至少保留一个订阅源，或移除订阅")
		}
		if r.Revision == "" {
			return errors.New("缺少配置版本，刷新状态后重试")
		}
		if len(edit.Retain) > 0 {
			old, err := s.read()
			if err != nil {
				return err
			}
			urls := make([]string, 0, len(edit.Retain)+len(edit.URLs))
			for _, idx := range edit.Retain {
				if idx < 0 || idx >= len(old.URLs) {
					return errors.New("订阅源索引无效")
				}
				urls = append(urls, old.URLs[idx])
			}
			edit.URLs = append(urls, edit.URLs...)
		}
	}
	if edit.Disabled != nil && len(edit.Disabled) != len(edit.URLs) {
		return errors.New("订阅源状态不完整")
	}
	// A pasted URL can match a private saved address that the browser cannot
	// see. The retained row and its selected enable state take precedence.
	if edit.Deduplicate && edit.Retain != nil {
		urls := edit.URLs[:0]
		seen := make(map[string]int, len(edit.URLs))
		for i, raw := range edit.URLs {
			if !validSource(raw) {
				return fmt.Errorf("来源 %d 需要有效的公网 HTTPS 地址", i+1)
			}
			key := feedKey(raw)
			if j := seen[key]; j != 0 {
				if i < len(edit.Retain)+edit.Replaced {
					return fmt.Errorf("修改后地址与来源 %d 重复，未保存", j)
				}
				continue
			}
			seen[key] = len(urls) + 1
			if edit.Disabled != nil {
				edit.Disabled[len(urls)] = edit.Disabled[i]
			}
			urls = append(urls, raw)
		}
		edit.URLs = urls
		if edit.Disabled != nil {
			edit.Disabled = edit.Disabled[:len(urls)]
		}
	}
	if len(edit.URLs) > maxFeeds {
		return fmt.Errorf("最多 %d 个不同的订阅源", maxFeeds)
	}
	if len(edit.Disabled) > 0 && !slices.Contains(edit.Disabled, false) {
		return errors.New("至少启用一个订阅源，或暂停整个过滤服务")
	}
	return s.configureSources(edit.Days, edit.URLs, edit.Keep, edit.Disabled)
}

func updateFeeds(r request, body io.Reader) error {
	if r.Op == "feeds-stop" {
		if err := feeds.stop(); err != nil {
			return err
		}
		if command(8, "/etc/init.d/axclock", "restart") != nil {
			return errors.New("订阅已移除，调度服务重启失败")
		}
		return nil
	}
	if r.Op == "feeds-now" {
		if err := feeds.queue(); err != nil {
			return err
		}
	} else if err := feeds.edit(r, body); err != nil {
		return err
	}
	if !feeds.due(time.Now().Unix()) {
		return nil
	}
	if command(2, "/bin/ubus", "call", "service", "signal", `{"name":"axclock","signal":10}`) == nil {
		return nil
	}
	if command(8, "/etc/init.d/axclock", "start") != nil {
		return errors.New("配置已保存，调度服务启动失败")
	}
	return nil
}
