package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const timetable = data + "/schedule.json"
const timeValidFile = "/var/state/dnsmasqsec" // OpenWrt's 25-dnsmasqsec NTP hook

var beijing = time.FixedZone("CST", 8*3600)

// Only the scheduler's fixed messages are keys. Keep retries independent
// from reporting and keep the timestamps in this process, never on disk.
type clockWarnings struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (w *clockWarnings) allow(message string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if previous, ok := w.last[message]; ok && !now.Before(previous) && now.Sub(previous) < 30*time.Minute {
		return false
	}
	if w.last == nil {
		w.last = make(map[string]time.Time)
	}
	w.last[message] = now
	return true
}

var warnings clockWarnings

func clockLog(level, message string) {
	if warnings.allow(message, time.Now()) {
		command(2, "logger", "-p", level, "-t", "axclock", message)
	}
}

type slot struct {
	Days     int // bit zero is Monday, zero disables this schedule
	From, To string
}
type schedule struct{ Proxy, Hotspot, Drive slot }

func (s slot) valid() bool {
	if s.Days < 0 || s.Days > 127 {
		return false
	}
	if s.Days == 0 {
		return true
	}
	for _, v := range []string{s.From, s.To} {
		if _, e := time.Parse("15:04", v); e != nil || len(v) != 5 {
			return false
		}
	}
	return true
}
func (s slot) open(t time.Time) bool {
	if s.Days == 0 {
		return true
	}
	t = t.In(beijing)
	hm := t.Format("15:04")
	day := (int(t.Weekday()) + 6) % 7
	if s.From > s.To && hm < s.To {
		day = (day + 6) % 7
	}
	if s.Days&(1<<day) == 0 {
		return false
	}
	if s.From == s.To {
		return true
	}
	if s.From < s.To {
		return hm >= s.From && hm < s.To
	}
	return hm >= s.From || hm < s.To
}

// Test only actual boundaries, including midnight for full-day slots.
// Consecutive full days are one interval and Sunday wraps into Monday.
func (s slot) nextChange(t time.Time) int64 {
	if s.Days == 0 || !s.valid() {
		return 0
	}
	t = t.In(beijing)
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, beijing)
	start, end := s.From, s.To
	if start == end {
		start, end = "00:00", "00:00"
	}
	if start > end {
		start, end = end, start
	}
	for day := range 8 {
		for _, stamp := range []string{start, end} {
			hm, _ := time.Parse("15:04", stamp)
			at := midnight.Add(time.Duration(24*day+hm.Hour())*time.Hour + time.Duration(hm.Minute())*time.Minute)
			if at.After(t) && s.open(at) != s.open(at.Add(-time.Second)) {
				return at.Unix()
			}
		}
	}
	return 0
}

func clockUsable(now time.Time, synced bool, uptime time.Duration) bool {
	// Without NTP, allow an RTC or a manually set clock after a boot grace period.
	return now.Unix() >= 1704067200 && (synced || uptime >= 2*time.Minute)
}

func clockReady(now time.Time) bool {
	if exists(timeValidFile) {
		return clockUsable(now, true, 0)
	}
	b, _ := os.ReadFile("/proc/uptime")
	sec, _, _ := strings.Cut(string(b), ".")
	n, _ := strconv.ParseInt(sec, 10, 64)
	return clockUsable(now, false, time.Duration(n)*time.Second)
}

func (s slot) active(t time.Time) bool {
	return s.Days == 0 || (s.valid() && clockReady(t) && s.open(t))
}

func (s schedule) valid() bool { return s.Proxy.valid() && s.Hotspot.valid() && s.Drive.valid() }

func decodeSchedule(b []byte) (schedule, bool) {
	// A missing/null day mask must not silently become an unrestricted service.
	invalid := slot{Days: -1}
	s := schedule{Proxy: invalid, Hotspot: invalid, Drive: invalid}
	if json.Unmarshal(b, &s) != nil || !s.valid() {
		return schedule{Proxy: invalid, Drive: invalid}, false
	}
	return s, true
}

func readPolicy(path string) (schedule, bool) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return schedule{}, true
	}
	if err != nil {
		b = nil
	}
	return decodeSchedule(b)
}
func policy() schedule {
	s, _ := readPolicy(timetable)
	return s
}

func scheduleStatus(s schedule, now time.Time) node {
	out := node{"now": now.Unix(), "ready": clockReady(now), "synced": exists(timeValidFile), "valid": s.valid(), "route": hasRoute()}
	for key, rule := range map[string]slot{"Proxy": s.Proxy, "Hotspot": s.Hotspot, "Drive": s.Drive} {
		out[key] = node{"open": rule.valid() && rule.open(now), "next": rule.nextChange(now)}
	}
	return out
}
func exists(path string) bool { _, e := os.Stat(path); return e == nil }
func saveSchedule(raw string) error {
	s, ok := decodeSchedule([]byte(raw))
	if !ok {
		return errors.New("调度日期或时段无效")
	}
	old := policy()
	if old == s {
		return nil
	}
	if e := saveJSON(timetable, s); e != nil {
		return e
	}
	if command(8, "/etc/init.d/axclock", "restart") != nil {
		saveJSON(timetable, old)
		return errors.New("调度服务启动失败")
	}
	return nil
}
func scheduled(p profile) profile {
	p.Enabled = p.Enabled && policy().Proxy.active(time.Now())
	return p
}

// Do not decode and validate hundreds of nodes every minute just because
// a Hosts subscription is active. Cache only the enable flag under the
// configuration lock. Re-evaluate time, live state and pending DNS each tick.
type proxyClock struct {
	boot                   stableRoute
	version                string
	enabled                bool
	proxy, drive, dnsRetry retryDelay
	health                 localHealth
}

// Give procd a chance to respawn the proxy. Back off repeated attempts
// without delaying a manual stop or the next scheduled closing boundary.
type retryDelay struct {
	next  time.Time
	delay time.Duration
}

func (r *retryDelay) due(now time.Time, failed bool, grace time.Duration) bool {
	if !failed {
		*r = retryDelay{}
		return false
	}
	if r.next.IsZero() {
		r.next = now.Add(grace)
	}
	if now.Before(r.next) {
		return false
	}
	r.delay = min(15*time.Minute, max(time.Minute, 2*r.delay))
	r.next = now.Add(r.delay)
	return true
}

// /proc/net/route can list both uplinks, in either order, during a handover.
func linkedRoute(read func(string) string) string {
	return routeIdentity(read("/proc/net/route"), func(dev string) bool {
		return read("/sys/class/net/"+dev+"/carrier") == "1"
	})
}

func routeIdentity(data string, up func(string) bool) string {
	var best string
	var metric uint64
	for line := range strings.Lines(data) {
		f := strings.Fields(line)
		if len(f) < 8 || f[0] == "lo" || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err != nil || flags&1 == 0 || flags&0x200 != 0 || !routeAddr(f[2]).Is4() {
			continue
		}
		if cost, err := strconv.ParseUint(f[6], 10, 32); err == nil && (best == "" || cost < metric) && (up == nil || up(f[0])) {
			best, metric = f[0]+"/"+f[2]+"/"+f[6], cost
		}
	}
	return best
}

func currentRoute() string {
	return linkedRoute(wiredText)
}

func hasRoute() bool { return currentRoute() != "" }

func (c *proxyClock) transition(path string, open, running, pending bool) (profile, bool) {
	version := revisionOf(path)
	if c.version == version && (open && c.enabled) == running && !pending {
		return profile{}, false
	}
	p, err := load(path)
	if err != nil {
		return profile{}, false
	}
	if c.version != version {
		c.proxy = retryDelay{}
		c.dnsRetry = retryDelay{}
	}
	c.version, c.enabled = version, p.Enabled
	return p, (open && p.Enabled) != running || pending
}

func (c *proxyClock) nextProxy(path string, now time.Time, open, configured, missing, pending bool) (profile, bool) {
	p, change := c.transition(path, open, configured, pending || missing)
	if pending && change && configured == (open && p.Enabled) && !missing {
		c.proxy = retryDelay{}
		return p, c.dnsRetry.due(now, true, 0)
	}
	c.dnsRetry = retryDelay{}
	if !change || !open || !p.Enabled || (configured && !missing) {
		// A manual stop or a closing boundary always wins.
		c.proxy = retryDelay{}
		return p, change
	}
	// Start a scheduled service immediately. Only a listener that disappeared
	// from a configured service may already be recovering through procd.
	var grace time.Duration
	if configured && !pending {
		grace = 30 * time.Second
	}
	return p, c.proxy.due(now, true, grace)
}

func (c *proxyClock) reconcile() bool {
	f, e := tryLock(run + "/lock")
	if e != nil {
		return false
	}
	defer f.Close()
	s := policy()
	now := time.Now()
	// The LAN switch, DHCP service and upstream station are never scheduled down.
	if s.valid() && (s.Hotspot.Days != 0 && clockReady(now) || s.Hotspot.Days == 0 && exists(run+"/ap-paused")) {
		op := "up"
		if !s.Hotspot.open(now) {
			op = "down"
		}
		if (op == "down" || exists(run+"/ap-paused")) && command(8, "/usr/libexec/ax-ap", op) != nil {
			clockLog("user.warn", "AP schedule failed; retrying later")
		}
	}
	configured := exists(runtimeConfig)
	open := s.Proxy.active(now)
	missing := open && configured && !ready()
	if !c.boot.waiting(now, open) {
		if p, change := c.nextProxy(current, now, open, configured, missing, dnsPending()); change {
			if err := activate(p, p); err != nil {
				clockLog("user.err", "Proxy schedule failed; check LAN management")
			} else {
				c.proxy = retryDelay{}
				c.dnsRetry = retryDelay{}
			}
		}
	}
	c.health.tick(now, open && configured && !missing && exists(runtimeConfig))
	lan := syncLAN()
	want := lan != "" && exists(driveKey) && s.Drive.active(now) && driveReady()
	if c.drive.due(now, want && (!exists(run+"/drive.pid") || !driveListeningAt(lan)), 0) {
		if command(6, driveService, "restart") != nil || !waitFor(driveListening, 4*time.Second) {
			clockLog("user.warn", "Drive not ready; retrying with backoff")
		} else {
			c.drive = retryDelay{}
		}
	}
	if !want && exists(run+"/drive.pid") {
		command(6, driveService, "stop")
	}
	return true
}

// Only the scheduler keeps a deadline. Workers always re-read the plan.
// A pending force/retry request bypasses the fast path entirely, including
// when its file cannot be inspected. No URLs or rules live in this cache.
type refreshStamp struct {
	dev, ino          uint64
	size              int64
	modified, changed syscall.Timespec
}

type refreshTimer struct {
	stamp refreshStamp
	until int64
}

const minRefreshTime = 1704067200 // Never issue TLS requests at the Unix epoch.

func refreshDue(t *refreshTimer, now int64, file, state string, deadline func(attempt) (int64, error)) bool {
	if now < minRefreshTime {
		return false
	}
	var st syscall.Stat_t
	if syscall.Stat(file, &st) != nil {
		if t != nil {
			*t = refreshTimer{}
		}
		return false
	}
	stamp := refreshStamp{st.Dev, st.Ino, st.Size, st.Mtim, st.Ctim}
	if t == nil || syscall.Stat(state, &st) != syscall.ENOENT {
		if t != nil {
			*t = refreshTimer{}
		}
		at, err := deadline(readAttempt(state, file))
		return err == nil && now >= at
	}
	// Recheck hourly even on filesystems with coarse timestamps. A large
	// backwards clock correction also invalidates the shortcut.
	if t.stamp == stamp && now < t.until && t.until-now <= 3600 {
		return false
	}
	*t = refreshTimer{}
	at, err := deadline(attempt{})
	if err != nil {
		return false
	}
	if at > now {
		*t = refreshTimer{stamp, min(at, now+3600)}
	}
	return now >= at
}

type updateClock struct{ nodes, hosts refreshTimer }

func (c *updateClock) pending(now int64, n nodeStore, s feedStore) string {
	if refreshDue(&c.nodes, now, n.file(), n.state(), n.deadline) {
		return "nodes"
	}
	if !s.paused() && refreshDue(&c.hosts, now, s.file(), s.state(), s.deadline) {
		return "feeds"
	}
	return ""
}

func clockLoop() {
	wake := make(chan os.Signal, 1)
	signal.Notify(wake, syscall.SIGUSR1)
	defer signal.Stop(wake)
	go travelLoop()
	// Allow the request that changed the schedule to finish and release its lock.
	time.Sleep(2 * time.Second)
	var proxy proxyClock
	var updates updateClock
	for {
		if !proxy.reconcile() {
			time.Sleep(5 * time.Second)
			continue
		}
		// Launch one low-priority worker. Transfers must not block service timers.
		if exists(startupWait) || !clockReady(time.Now()) {
			time.Sleep(5 * time.Second)
			continue
		}
		kind := updates.pending(time.Now().Unix(), subscriptions, feeds)
		if kind != "" && !locked(run+"/feed.lock") && !locked(subscriptions.job()) && hasRoute() && !portalActive() {
			go runUpdate(kind)
		}
		select {
		case <-time.After(time.Minute - time.Duration(time.Now().Second())*time.Second):
		case <-wake:
			// Coalesce edits and let the writer release the configuration lock.
			time.Sleep(600 * time.Millisecond)
		}
	}
}

func runUpdate(kind string) {
	c := exec.Command("/usr/libexec/axctl", kind)
	c.Env = append(os.Environ(), "GOMEMLIMIT=56MiB", "GOMAXPROCS=2")
	_ = c.Run()
}
