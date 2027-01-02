package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type plan struct {
	Auto             bool
	Order            []int
	Ranks            []int `json:",omitempty"` // optional sparse P1–P5 display positions
	Minutes, MaxMS   int
	From, To, Target string
	TimedOnly        bool
}

func single(index int) plan {
	return plan{Order: []int{index}, Minutes: 240, MaxMS: 350, From: "00:00", To: "00:00", Target: "cloudflare"}
}
func (p profile) plan() plan {
	if !p.Plan.Auto && len(p.Plan.Order) == 0 {
		return single(p.Selected)
	}
	return p.Plan
}
func (a plan) valid(n int) bool {
	if len(a.Order) < 1 || len(a.Order) > n || (!a.Auto && len(a.Order) > probeBudget) || a.Minutes < 5 || a.Minutes > 4320 || a.MaxMS < 50 || a.MaxMS > 4500 {
		return false
	}
	if a.Target != "cloudflare" && a.Target != "gstatic" {
		return false
	}
	if len(a.Ranks) > 0 {
		if a.Auto || len(a.Ranks) != len(a.Order) {
			return false
		}
		for i, r := range a.Ranks {
			if r < 1 || r > probeBudget || i > 0 && r <= a.Ranks[i-1] {
				return false
			}
		}
	}
	for _, t := range []string{a.From, a.To} {
		if _, e := time.Parse("15:04", t); e != nil || len(t) != 5 {
			return false
		}
	}
	seen := map[int]bool{}
	for _, idx := range a.Order {
		if idx < 0 || idx >= n || seen[idx] {
			return false
		}
		seen[idx] = true
	}
	return true
}
func (a plan) allowed(t time.Time) bool {
	if a.From == a.To {
		return true
	}
	hm := t.In(time.FixedZone("CST", 8*3600)).Format("15:04")
	if a.From < a.To {
		return hm >= a.From && hm < a.To
	}
	return hm >= a.From || hm < a.To
}
func (a plan) url() string {
	if a.Target == "gstatic" {
		return "https://www.gstatic.com/generate_204"
	}
	return "https://cp.cloudflare.com/generate_204"
}

func label(i int) string { return fmt.Sprintf("AX-%d", i+1) }
func setNodes(c node, p profile) {
	order := p.plan().Order
	var proxies []node
	var names []string
	for i, index := range order {
		n := node{}
		for k, v := range p.Nodes[index] {
			n[k] = v
		}
		name := "AX-OUT"
		if len(order) > 1 {
			name = label(i)
		}
		n["name"] = name
		names = append(names, name)
		proxies = append(proxies, n)
	}
	c["proxies"] = proxies
	if len(order) > 1 {
		c["external-controller-unix"] = "control.sock"
		c["proxy-groups"] = []node{{"name": "AX-OUT", "type": "select", "proxies": names}}
	}
}

type api struct {
	client  *http.Client
	aliases []int // logical priority -> unchanged running AX-n
}

func (c api) alias(i int) string {
	if len(c.aliases) == 0 {
		return label(i)
	}
	return label(c.aliases[i])
}

func localAPI(sock string) api {
	return api{client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", sock)
		},
		MaxIdleConns: 2, IdleConnTimeout: 15 * time.Second,
	}}}
}
func (c api) call(method, path string, b []byte, v any) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, method, "http://localhost"+path, bytes.NewReader(b))
	if e != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	res, e := c.client.Do(req)
	if e != nil {
		return false
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return false
	}
	return v == nil || json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(v) == nil
}
func (c api) active() int {
	var res struct{ Now string }
	if c.call("GET", "/proxies/AX-OUT", nil, &res) {
		if v, ok := strings.CutPrefix(res.Now, "AX-"); ok {
			if slot, err := strconv.Atoi(v); err == nil && slot >= 1 && slot <= maxNodes && label(slot-1) == res.Now {
				if len(c.aliases) > 0 {
					return slices.Index(c.aliases, slot-1)
				}
				return slot - 1
			}
		}
	}
	return -1
}
func (c api) delay(i int, target string) int {
	var r struct{ Delay int }
	if !c.call("GET", "/proxies/"+c.alias(i)+"/delay?timeout=5000&expected=204&url="+url.QueryEscape(target), nil, &r) {
		return 0
	}
	// Mihomo can return a positive delay for an unexpected HTTP status. Its
	// per-URL history separately records whether the requested 204 was seen.
	var detail struct {
		Extra map[string]struct {
			Alive   bool
			History []struct{ Delay int }
		}
	}
	if !c.call("GET", "/proxies/"+c.alias(i), nil, &detail) {
		return 0
	}
	s := detail.Extra[target]
	if !s.Alive || len(s.History) == 0 || s.History[len(s.History)-1].Delay != r.Delay {
		return 0
	}
	return r.Delay
}
func (c api) selectIndex(i int) bool {
	b, err := json.Marshal(node{"name": c.alias(i)})
	return err == nil && c.call("PUT", "/proxies/AX-OUT", b, nil)
}

const sock = run + "/control.sock"
const statsPath = run + "/lastcheck.json"
const watchPath = run + "/watch.json"

// Aliases exist only in tmpfs. Never accept controller alias numbers from LuCI.
type watchPlan struct {
	plan
	Aliases []int `json:",omitempty"`
}

func (a watchPlan) validAliases() bool {
	if len(a.Aliases) == 0 {
		return true
	}
	if a.Auto || len(a.Aliases) != len(a.Order) {
		return false
	}
	for i, v := range a.Aliases {
		if v < 0 || v >= maxNodes || slices.Contains(a.Aliases[:i], v) {
			return false
		}
	}
	return true
}

func readWatch() (watchPlan, error) {
	var a watchPlan
	b, e := os.ReadFile(watchPath)
	if e != nil || json.Unmarshal(b, &a) != nil || !a.valid(maxNodes) || !a.validAliases() || len(a.Order) < 2 {
		return watchPlan{}, errors.New("自动切换需启用至少两个节点")
	}
	return a, nil
}

// A cable can be replugged into a different network with the same gateway.
// Sample the link only at the boundaries of an actual measurement.
func probeUplink(read func(string) string) string {
	path := linkedRoute(read)
	dev, _, ok := strings.Cut(path, "/")
	if !ok {
		return ""
	}
	base := "/sys/class/net/" + dev + "/"
	return path + "/" + read(base+"ifindex") + "/" + read(base+"carrier_changes")
}

func probe(why, expected string) error {
	f, e := tryLock(run + "/probe.lock")
	if e != nil {
		if errors.Is(e, busyErr) {
			return errors.New("节点探测中")
		}
		return e
	}
	defer f.Close()
	version := revisionOf(runtimeConfig, watchPath)
	w, err := readWatch()
	a := w.plan
	if expected != "" && expected != revision() {
		return staleErr
	}
	if err != nil {
		return err
	}
	now := time.Now()
	if !policy().Proxy.active(now) || why == "定时" && !a.allowed(now) || why == "连接失败" && a.TimedOnly {
		return staleErr
	}
	uplink := probeUplink(wiredText)
	if uplink == "" {
		return errors.New("上游未连接，已跳过探测")
	}
	c := localAPI(sock)
	c.aliases = w.Aliases
	defer c.client.CloseIdleConnections()
	last := lastCheck(a)
	if a.Auto && (last.Pool == "" || len(last.Entries) != len(a.Order)) {
		id, entries := readPool(runtimeConfig, a.Target)
		if id != "" && len(entries) == len(a.Order) {
			if last.Pool != "" && id != last.Pool {
				last = sample{}
			}
			last.Pool, last.Entries = id, entries
		}
		if len(last.History) == 0 && proxyClockReady(now) {
			last.restore(readExitHint(exitHintPath), len(a.Order), now.Unix())
		}
	}
	result, e := c.measure(a, a.url(), last, why == "连接失败")
	if e != nil {
		return e
	}
	// The five network checks can take tens of seconds. Only serialize the
	// final selection and never apply an old slot to a new proxy group.
	lock, e := tryLock(run + "/lock")
	if e != nil {
		return e
	}
	defer lock.Close()
	if version != revisionOf(runtimeConfig, watchPath) || !policy().Proxy.active(time.Now()) || why != "手动" && portalActive() {
		return staleErr
	}
	if uplink != probeUplink(wiredText) {
		return errors.New("上游网络已变化，本轮探测结果已丢弃")
	}
	switched := result.Choice >= 0 && result.Choice != result.started
	if switched {
		if c.active() != result.started {
			return staleErr
		}
		if e = c.applyChoice(result.Choice); e != nil {
			return e
		}
	}
	if switched || result.Choice >= 0 && exists(liveExit) {
		if p, err := load(current); err == nil && len(p.Nodes) > 0 && result.Choice < len(p.plan().Order) {
			rememberExit(p.Nodes[p.plan().Order[result.Choice]], false)
		}
	}
	now = time.Now()
	result.When, result.Reason, result.Target = now.Unix(), why, a.Target
	if err := saveJSON(statsPath, result); err != nil {
		return err
	}
	if a.Auto && proxyClockReady(now) {
		// A full/read-only overlay must not break live selection.
		result.remember(exitHintPath, last, bootHintClock())
	}
	return nil
}

func (c api) measure(a plan, target string, previous sample, urgent bool) (sample, error) {
	current := c.active()
	if current < 0 || current >= len(a.Order) {
		return sample{}, errors.New("代理控制接口未就绪")
	}
	other := single(0)
	if a.Target == other.Target {
		other.Target = "gstatic"
	}
	s, err := a.measureExit(current, previous, urgent, func(i int) int {
		delay := c.delay(i, target)
		// One unhealthy test site must not cost a working exit.
		if i == current && delay == 0 && target == a.url() {
			return c.delay(i, other.url())
		}
		return delay
	})
	s.started = current
	return s, err
}

// A verified response, even a slow one, ends a fault check immediately.
// Do not change rankings, switch exits or postpone the regular sweep.
var errHealthyExit = errors.New("当前出口验证正常")

func (a plan) measureExit(current int, previous sample, urgent bool, measure func(int) int) (sample, error) {
	if urgent || !a.Auto {
		d := measure(current)
		if d > 0 && urgent {
			return sample{}, errHealthyExit
		}
		if d > 0 {
			delays := make([]int, len(a.Order))
			for i := range delays {
				delays[i] = -1
			}
			delays[current] = d
			return sample{checkResult: checkResult{Choice: current, Delay: delays}}, nil
		}
		check := measure
		measure = func(i int) int {
			if i == current {
				return 0
			}
			return check(i)
		}
	}
	var result sample
	if a.Auto {
		result = a.autoSelect(current, previous, time.Now().Unix(), urgent, measure)
	} else {
		result.Choice, result.Delay = choose(a, measure)
	}
	return result, nil
}

func (c api) applyChoice(pick int) error {
	if pick >= 0 && pick != c.active() && (!c.selectIndex(pick) || c.active() != pick) {
		return errors.New("节点切换失败")
	}
	return nil
}

func lastCheck(a plan) sample {
	b, _ := os.ReadFile(statsPath)
	return decodeCheck(a, b)
}

func decodeCheck(a plan, b []byte) sample {
	var s sample
	n := len(a.Order)
	if json.Unmarshal(b, &s) != nil || s.Target != a.Target {
		return sample{}
	}
	if !a.Auto {
		if len(s.Slots) != 0 || len(s.Delay) != n || len(s.History) != 0 {
			return sample{}
		}
		return s
	}
	full := min(n, probeBudget)
	reduced := n > probeBudget && len(s.History) == n && len(s.Slots) == probeBudget-1
	if len(s.Slots) != len(s.Delay) || len(s.Slots) != full && !reduced ||
		len(s.History) != 0 && len(s.History) != n {
		return sample{}
	}
	for k, slot := range s.Slots {
		if slot < 0 || slot >= n || slices.Contains(s.Slots[:k], slot) {
			return sample{}
		}
	}
	// Preserve the last round on a live upgrade from the single-round format.
	if len(s.History) == 0 && s.When > 0 {
		s.History = make([]quality, n)
		for k, i := range s.Slots {
			s.History[i].observe(s.When, s.Delay[k])
		}
		s.Covered = len(s.Slots)
	}
	return s
}
func activePlan(a plan) (watchPlan, int) {
	if len(a.Order) == 1 {
		return watchPlan{plan: a}, 0
	}
	w, err := readWatch()
	if err != nil || len(w.Order) != len(a.Order) {
		return watchPlan{}, -1
	}
	c := localAPI(sock)
	defer c.client.CloseIdleConnections()
	c.aliases = w.Aliases
	i := c.active()
	if i >= len(a.Order) {
		i = -1
	}
	return w, i
}

func watchInfo(p profile, running bool) node {
	a := p.plan()
	info := node{"plan": a, "active": -1}
	if p.Enabled && running {
		_, i := activePlan(a)
		info["active"] = i
		if len(a.Order) > 1 && i >= 0 {
			info["last"] = lastCheck(a).checkResult
		}
	}
	return info
}

// Only the pinned core emits this marker. It contains a process-local
// fingerprint, never a destination address or account name.
func failureTag(message string) (uint64, bool) {
	key, ok := strings.CutPrefix(message, "AX-OUT miss ")
	if !ok || len(key) != 16 {
		return 0, false
	}
	tag, err := strconv.ParseUint(key, 16, 64)
	return tag, err == nil
}

type failureWindow [2]struct {
	tag uint64
	at  time.Time
}

// Count distinct targets, not core retries or repeated requests to a
// broken site. A reconnect to the controller starts a fresh window.
func (w *failureWindow) add(tag uint64, now time.Time) bool {
	slot := -1
	for i, e := range w {
		if e.at.IsZero() || now.Sub(e.at) >= time.Minute {
			slot = i
		} else if e.tag == tag {
			w[i].at = now
			return false
		}
	}
	if slot >= 0 {
		w[slot].tag, w[slot].at = tag, now
		return false
	}
	*w = failureWindow{}
	return true
}

// The core streams one JSON object per line. Skip unrelated warnings
// without decoding them and discard an oversized record in its entirety.
func readFailures(res *http.Response, events chan<- time.Time) {
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return
	}
	var window failureWindow
	reader := bufio.NewReaderSize(res.Body, 4096)
	discard := false
	for {
		line, err := reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			discard = true
			continue
		}
		if err != nil {
			return
		}
		if discard || !bytes.Contains(line, []byte("AX-OUT miss ")) {
			discard = false
			continue
		}
		var event struct{ Payload string }
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		if tag, ok := failureTag(event.Payload); ok {
			now := time.Now()
			if window.add(tag, now) {
				select {
				case events <- now:
				default:
				}
			}
		}
	}
}

func failureStream(events chan<- time.Time) {
	c := localAPI(sock)
	delay := 5 * time.Second
	for {
		start := time.Now()
		if res, err := c.client.Get("http://localhost/logs?level=warning"); err == nil {
			readFailures(res, events)
		}
		c.client.CloseIdleConnections()
		if time.Since(start) >= time.Minute {
			delay = 5 * time.Second
		}
		time.Sleep(delay)
		delay = min(time.Minute, 2*delay)
	}
}

// This cooldown is independent of the latest published result. A manual
// check must not erase it. Drop queued events from before a probe.
type faultBudget struct {
	next  time.Time
	delay time.Duration
}

func (b faultBudget) ready(now, event time.Time, last int64) bool {
	age := now.Unix() - last
	return !event.Before(b.next) && now.Sub(event) < time.Minute && (last == 0 || age < 0 || age >= 300)
}
func (b *faultBudget) finish(now time.Time, err error) {
	if err == errHealthyExit {
		b.delay = min(30*time.Minute, max(5*time.Minute, b.delay*2))
	} else {
		b.delay = 0
	}
	b.next = now.Add(max(5*time.Minute, b.delay))
}

// Wake less often between scheduled checks. Keep the short startup/retry
// cadence and accept live failure signals independently of the timer.
func watchInterval(now, last int64, minutes int) time.Duration {
	if last > 0 && now >= last {
		if remaining := int64(minutes)*60 - (now - last); remaining > 15 {
			return time.Duration(min(remaining, 60)) * time.Second
		}
	}
	return 15 * time.Second
}

func monitor(a plan) {
	signals := make(chan time.Time, 1)
	if !a.TimedOnly {
		go failureStream(signals)
	}
	tick := time.NewTimer(15 * time.Second)
	defer tick.Stop()
	var budget faultBudget
	var timedRetry retryDelay
	var lastAttempt time.Time
	var last checkResult
	var lastVersion string
	for {
		var event time.Time
		select {
		case <-tick.C:
			t := time.Now()
			if !a.allowed(t) {
				// Schedules have minute precision. Recheck at the boundary.
				tick.Reset(time.Minute - t.Sub(t.Truncate(time.Minute)))
				continue
			}
			tick.Reset(watchInterval(t.Unix(), last.When, a.Minutes))
		case event = <-signals:
		}
		now := time.Now()
		if now.Sub(lastAttempt) < time.Minute {
			continue
		}
		if v := revisionOf(statsPath); v != lastVersion {
			last, lastVersion = lastCheck(a).checkResult, v
			timedRetry = retryDelay{}
		}
		reason := "定时"
		if !event.IsZero() {
			if !budget.ready(now, event, last.When) {
				continue
			}
			reason = "连接失败"
		} else if since := now.Unix() - last.When; now.Before(timedRetry.next) || last.When > 0 && since >= 0 && since < int64(a.Minutes)*60 {
			continue
		}
		if !hasRoute() || portalActive() {
			continue
		}
		lastAttempt = now
		err := probe(reason, "")
		if !event.IsZero() {
			budget.finish(time.Now(), err)
		} else {
			timedRetry.due(time.Now(), err != nil, 0)
		}
	}
}
