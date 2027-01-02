package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const startupFile = data + "/proxy-start"
const startupWait = run + "/proxy-wait"

func startupMode(path string) string {
	b, _ := os.ReadFile(path)
	switch string(b) {
	case "auto", "manual":
		return string(b)
	}
	return "last"
}

func saveStartup(path, mode string) error {
	switch mode {
	case "last", "auto", "manual":
		if startupMode(path) == mode {
			return nil
		}
		return save(path, []byte(mode))
	}
	return errors.New("开机选项无效")
}

// Run once from S18. Restarting the scheduler or renewing a DHCP lease must
// never undo a manual stop. Only persist a changed master switch, retaining
// the previous working node backup.
func bootProfile(path, mode string) (profile, error) {
	p, err := load(path)
	if err != nil {
		p, err = recoverProfile(path, mode, check)
		if err == nil {
			clockLog("user.warn", "Recovered truncated proxy profile from previous configuration")
		}
		return p, err
	}
	if len(p.Nodes) == 0 {
		return p, err
	}
	enabled := mode == "auto" || mode == "last" && p.Enabled
	if enabled == p.Enabled {
		return p, nil
	}
	p.Enabled = enabled
	b, err := encodeProfile(p)
	if err != nil {
		return profile{}, err
	}
	return p, save(path, b)
}

// A missing profile is a legitimate clean install / removal. Repair only
// a damaged regular file and only from a verified, committed predecessor.
// Never infer the last switch from an older copy.
func recoverProfile(path, mode string, validate func(profile) error) (profile, error) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxProfile {
		return profile{}, profileErr
	}
	// A complete document may be from a newer firmware. Do not replace it
	// on a schema mismatch, or on a transient read error.
	if b, e := os.ReadFile(path); e != nil || json.Valid(b) {
		return profile{}, profileErr
	}
	prev := filepath.Join(filepath.Dir(path), "previous.json")
	fi, err = os.Lstat(prev)
	if err != nil || !fi.Mode().IsRegular() {
		return profile{}, profileErr
	}
	p, err := load(prev)
	if err != nil || len(p.Nodes) == 0 {
		return profile{}, profileErr
	}
	p.Enabled = mode == "auto"
	if err = validate(p); err != nil {
		return profile{}, err
	}
	b, err := encodeProfile(p)
	if err != nil {
		return profile{}, err
	}
	if err = save(path, b); err != nil {
		return profile{}, err
	}
	return p, nil
}

// Cold boot only, before any workers. os.CreateTemp(".ax-") appends a
// decimal uint32. Do not follow links or touch unrelated dot files.
func cleanStages(dir string) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	changed := false
	for _, file := range files {
		suffix, ok := strings.CutPrefix(file.Name(), ".ax-")
		if !ok || !file.Type().IsRegular() {
			continue
		}
		if _, err := strconv.ParseUint(suffix, 10, 32); err == nil && os.Remove(filepath.Join(dir, file.Name())) == nil {
			changed = true
		}
	}
	if changed {
		_ = syncStoreDir(dir)
	}
}

func bootProxy() error {
	cleanStages(data)
	cleanStages(hostsDir)
	cleanStages(hostsDir + "/active")
	if err := recoverHosts(hostsDir); err != nil {
		clockLog("user.err", "Interrupted Hosts update needs attention")
	}
	p, err := bootProfile(current, startupMode(startupFile))
	if err != nil {
		return err
	}
	if !p.Enabled {
		return prepareRuntime(profile{})
	}
	// Install the LAN guard before netifd. Keep dnsmasq on direct DNS for
	// time sync until listeners can be started. Timed-off traffic stays direct.
	if err = save(startupWait, []byte("1")); err != nil {
		return err
	}
	if policy().Proxy.active(time.Now()) {
		return command(5, route, "boot")
	}
	return nil
}

type stableRoute struct {
	route          string
	since          time.Time
	failedLink     string
	retryAt        time.Time
	shortRetryUsed bool
}

// A step is enough to try the always-on proxy, not to run schedules or feeds.
// Compare elapsed wall and boot time to reject another jump after the event.
// /proc/uptime truncates and sysinfo rounds up, so allow two seconds of skew.
func validNTPStep(now time.Time, up int64, stamp string) bool {
	u, w, ok := strings.Cut(strings.TrimSpace(stamp), " ")
	at, errUp := strconv.ParseInt(u, 10, 64)
	wall, errWall := strconv.ParseInt(w, 10, 64)
	if !ok || errUp != nil || errWall != nil || at <= 0 || at > up || up-at >= 120 ||
		!clockUsable(time.Unix(wall, 0), true, 0) || wall > now.Unix() {
		return false
	}
	elapsed, age := up-at, now.Unix()-wall
	return age >= 2 && elapsed >= 2 && age >= elapsed-2 && age <= elapsed+2
}

func proxyClockReady(now time.Time) bool {
	if clockReady(now) {
		return true
	}
	stamp, err := os.ReadFile(run + "/ntp-step")
	return err == nil && validNTPStep(now, bootSeconds(), string(stamp))
}

func (g *stableRoute) sample(now time.Time, route string, ok bool) bool {
	if !ok || route == "" {
		*g = stableRoute{}
		return false
	}
	if route != g.route || now.Before(g.since) {
		g.route, g.since = route, now
		return false
	}
	return now.Sub(g.since) >= 5*time.Second
}

// Once a route passes the first local DNS check, let its stability timer
// overlap clock sync. Recheck DNS before release, not on every NTP wait tick.
func (g *stableRoute) bootReady(now time.Time, link string, clockOK, memOK bool, checkDNS func() bool) bool {
	if link == "" || !memOK {
		*g = stableRoute{}
		return false
	}
	if link == g.failedLink && now.Before(g.retryAt) {
		return false
	}
	if !clockOK && link == g.route {
		return false
	}
	if !checkDNS() {
		// A working resolver may briefly reload Hosts as the LAN comes up.
		// Shorten just this retry and still require two fresh successes.
		delay := 20 * time.Second
		if link == g.route && !g.shortRetryUsed {
			delay = 10 * time.Second
			g.shortRetryUsed = true
		}
		g.route, g.since = "", time.Time{}
		g.failedLink, g.retryAt = link, now.Add(delay)
		return false
	}
	g.failedLink = ""
	return g.sample(now, link, true) && clockOK
}

// Called with the configuration lock. The marker exists only on a cold boot.
// Keep ordinary steady-state health checks independent from this gate.
func (g *stableRoute) waiting(now time.Time, open bool) bool {
	if !exists(startupWait) {
		return false
	}
	if open {
		// Include the carrier generation even if the new gateway is identical.
		if !g.bootReady(now, probeUplink(wiredText), proxyClockReady(now), available() >= 96, dnsReady) {
			return true
		}
	} else {
		*g = stableRoute{}
		if !clockReady(now) || command(5, route, "down") != nil {
			return true
		}
	}
	return os.Remove(startupWait) != nil
}
