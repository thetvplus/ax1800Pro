package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Both controls require a dedicated LAN radio. Never target the uplink.
func dedicatedAP(w radioMap) string {
	device := ""
	for id, iface := range w {
		if iface.Device == "" || iface.Disabled == "1" || w[iface.Device].Disabled == "1" {
			continue
		}
		if iface.Mode != "ap" {
			continue
		}
		if device != "" || iface.Network != "lan" || (id != "ax_wired" && id != "default_"+iface.Device) {
			return ""
		}
		device = iface.Device
	}
	if device == "" || w[device].Country != "CN" {
		return ""
	}
	for _, iface := range w {
		if iface.Device == device && iface.Disabled != "1" && iface.Mode != "ap" {
			return ""
		}
	}
	if device == "radio0" && w[device].Band == "5g" {
		return "phy0-ap0"
	}
	if device == "radio1" && w[device].Band == "2g" {
		return "phy1-ap0"
	}
	return ""
}

func autoAP(w radioMap) string {
	dev := dedicatedAP(w)
	if dev == "" {
		return ""
	}
	r := w["radio"+dev[3:4]]
	var allowed []string
	if r.Channel != "auto" || (r.AutoTune != "" && r.AutoTune != "1") || json.Unmarshal(r.Channels, &allowed) != nil {
		return ""
	}
	if dev == "phy0-ap0" && r.HTMode == "HE80" && slices.Equal(allowed, []string{"36", "40", "44", "48", "149", "153", "157", "161"}) ||
		dev == "phy1-ap0" && r.HTMode == "HE20" && slices.Equal(allowed, []string{"1", "6", "11"}) {
		return dev
	}
	return ""
}

type airtime struct {
	active, busy, tx int64
	noise            int
}

func readSurvey(raw string) (int, map[int]airtime) {
	current, freq := 0, 0
	out := make(map[int]airtime)
	for line := range strings.SplitSeq(raw, "\n") {
		label, rest, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		if label == "frequency" {
			freq = 0
		}
		fields := strings.Fields(rest)
		if len(fields) < 2 {
			continue
		}
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			continue
		}
		if label == "frequency" && fields[1] == "MHz" && n > 0 && n < 10000 {
			freq = int(n)
			a := airtime{busy: -1}
			if strings.Contains(rest, "[in use]") {
				if current != 0 {
					return 0, nil
				}
				current = freq
				// ath11k omits TX time off channel. On the live channel
				// it is needed to exclude the AP's own transmissions.
				a.tx = -1
			}
			out[freq] = a
			continue
		}
		if freq == 0 {
			continue
		}
		a := out[freq]
		if label == "noise" && fields[1] == "dBm" && n >= -120 && n <= -20 {
			a.noise = int(n)
			out[freq] = a
		}
		if fields[1] != "ms" || n < 0 || n > 1<<52 {
			continue
		}
		switch label {
		case "channel active time":
			a.active = n
		case "channel busy time":
			a.busy = n
		case "channel transmit time":
			a.tx = n
		}
		out[freq] = a
	}
	return current, out
}

func (a airtime) percent(minimum int64) int {
	if a.tx < 0 || a.busy < a.tx || a.busy > a.active || a.active-a.tx < minimum {
		return -1
	}
	return int((a.busy - a.tx) * 100 / (a.active - a.tx))
}

var nonDFS = []int{5180, 5200, 5220, 5240, 5745, 5765, 5785, 5805}
var channels24 = []int{2412, 2437, 2462}

// Prefer a clear primary, then its 40 MHz partner. A relative noise
// penalty is bounded to four load points and needs comparable readings.
func primary(band []int, loads []int, survey map[int]airtime, limit int) int {
	floor, noiseOK := 0, true
	for i, f := range band {
		if loads[i] >= 0 && loads[i] <= limit {
			noise := survey[f].noise
			noiseOK = noiseOK && noise != 0
			floor = min(floor, noise)
		}
	}
	best, target := 1000, 0
	for i, f := range band {
		p := loads[i]
		if p < 0 || p > limit {
			continue
		}
		score := 4 * p
		if len(band) == 4 {
			score += loads[i^1]
		}
		if noiseOK {
			score += 2 * min(8, survey[f].noise-floor)
		}
		if score < best {
			best, target = score, f
		}
	}
	return target
}

// Require every constituent of the alternative 80 MHz block to be
// quieter, and both its mean and chosen primary to improve by 20 points.
func quieter(freq, load int, survey map[int]airtime) int {
	if load < 50 || load > 100 {
		return 0
	}
	var loads [4]int
	if slices.Contains(channels24, freq) {
		for i, f := range channels24 {
			loads[i] = -1
			if f != freq {
				loads[i] = survey[f].percent(50)
			}
		}
		return primary(channels24, loads[:3], survey, load-20)
	}
	i := slices.Index(nonDFS, freq)
	if i < 0 {
		return 0
	}
	other := nonDFS[:4]
	if i < 4 {
		other = nonDFS[4:]
	}
	sum := 0
	for j, f := range other {
		p := survey[f].percent(50)
		if p < 0 || p > load-10 {
			return 0
		}
		loads[j] = p
		sum += p
	}
	if sum > 4*(load-20) {
		return 0
	}
	return primary(other, loads[:], survey, load-20)
}

type channelMonitor struct {
	version              string
	when, hold           time.Time
	last                 airtime
	freq, candidate      int
	near                 int
	busy, idle, idleBusy bool
	links                map[time.Duration]linkReading
}

func (m *channelMonitor) sample(now time.Time, version string, freq int, a airtime) int {
	old := m.last
	delta := airtime{active: a.active - old.active, busy: a.busy - old.busy, tx: a.tx - old.tx}
	elapsed := now.Sub(m.when)
	usable := m.version == version && m.freq == freq && old.percent(1) >= 0 && a.percent(1) >= 0 &&
		elapsed >= 4*time.Minute && elapsed <= 8*time.Minute && delta.active <= elapsed.Milliseconds()+5000
	m.version, m.freq, m.last, m.when = version, freq, a, now
	if !usable {
		return -1
	}
	return delta.percent(120000)
}

func (m *channelMonitor) observe(now time.Time, version string, freq int, a airtime, stations string) (radioQuality, bool) {
	load := m.sample(now, version, freq, a)
	busy, idle := load >= 50, stations == ""
	q := radioQuality{Freq: freq, Busy: load, Congested: busy && m.busy}
	links := readLinks(stations)
	if load >= 0 {
		q.compare(m.links, links)
	}
	if load >= 0 && load < 30 && closeLinks(m.links, links, stations, -55, true) {
		m.near = min(2, m.near+1)
	} else {
		m.near = 0
	}
	// Only count intervals with no stations at either end. A busy upload,
	// a weak client, or a single burst should not even start a scan.
	idleBusy := busy && idle && m.idle
	scan := idleBusy && m.idleBusy && !now.Before(m.hold)
	m.busy, m.idle, m.idleBusy, m.links = busy, idle, idleBusy, links
	return q, scan
}

func idleAP(dev string, freq int) bool {
	b, e := radioOutput("", "ubus", "call", "hostapd."+dev, "get_status")
	var state struct {
		Status string
		Freq   int
	}
	if e != nil || json.Unmarshal(b, &state) != nil || state.Status != "ENABLED" || state.Freq != freq {
		return false
	}
	// Also catch associations still being negotiated by hostapd.
	b, e = radioOutput("", "ubus", "call", "hostapd."+dev, "get_clients")
	var ap struct {
		Freq    int
		Clients map[string]json.RawMessage
	}
	if e != nil || json.Unmarshal(b, &ap) != nil || ap.Freq != freq || ap.Clients == nil || len(ap.Clients) != 0 {
		return false
	}
	clients, e := radioOutput("", "iw", "dev", dev, "station", "dump")
	return e == nil && len(clients) == 0
}

func switchArgs(target int) string {
	width, center, offset := 20, target, 0
	if i := slices.Index(nonDFS, target); i >= 0 {
		width, center, offset = 80, nonDFS[i/4*4]+30, 1-2*(i%2)
	} else if !slices.Contains(channels24, target) {
		return ""
	}
	return fmt.Sprintf(`{"freq":%d,"bcn_count":8,"center_freq1":%d,"bandwidth":%d,"sec_channel_offset":%d,"force":false}`, target, center, width, offset)
}

// A scan attempt consumes the budget even if it fails, yields stale
// counters, or disagrees with the first scan. Never loop on noisy results.
func (m *channelMonitor) confirm(previous, target int) bool {
	if target == 0 {
		return false
	}
	if previous == 0 {
		m.candidate = target
		m.hold = time.Time{}
		return false
	}
	return target == previous
}

func canSurvey(now time.Time, ver string, wired bool) bool {
	s := policy()
	return s.valid() && s.Hotspot.active(now) && !portalActive() && radioUnchanged(ver, wired)
}

// Called by the existing five-minute scheduler. No background scan under
// normal load, no channel changes written to flash or forced reload.
func (m *channelMonitor) check(now time.Time, ver string, wired bool) {
	previous := m.candidate
	m.candidate = 0
	if !canSurvey(now, ver, wired) {
		return
	}
	w := radioConfig("wireless")
	dev := dedicatedAP(w)
	if dev == "" {
		return
	}
	b, e := radioOutput("", "iw", "dev", dev, "survey", "dump")
	if e != nil {
		return
	}
	freq, stats := readSurvey(string(b))
	band := nonDFS
	if dev == "phy1-ap0" {
		band = channels24
	}
	if !slices.Contains(band, freq) {
		return
	}
	clients, e := radioOutput("", "iw", "dev", dev, "station", "dump")
	if e != nil {
		return
	}
	q, scan := m.observe(now, ver, freq, stats[freq], string(clients))
	if q.Busy >= 0 {
		_ = saveJSON(qualityFile, radioSnapshot{ver, bootSeconds(), q})
	}
	if !scan || autoAP(w) != dev || locked(run+"/lock") || exists(powerTrial) || !canSurvey(time.Now(), ver, wired) || !idleAP(dev, freq) {
		return
	}
	m.hold = now.Add(30 * time.Minute)
	args := []string{"dev", dev, "scan", "freq"}
	for _, f := range band {
		args = append(args, strconv.Itoa(f))
	}
	if command(6, "iw", append(args, "passive")...) != nil {
		return
	}
	b, e = radioOutput("", "iw", "dev", dev, "survey", "dump")
	current, after := readSurvey(string(b))
	if e != nil || current != freq {
		return
	}
	// ath11k replaces off-channel samples on scan. Do not use unchanged
	// data left over from boot ACS or the preceding scan as confirmation.
	for _, f := range band {
		if after[f] == stats[f] {
			delete(after, f)
		}
	}
	target := quieter(freq, q.Busy, after)
	if !m.confirm(previous, target) {
		return
	}
	lock, e := tryLock(run + "/lock")
	if e != nil {
		return
	}
	defer lock.Close()
	if exists(powerTrial) || !canSurvey(time.Now(), ver, wired) || !idleAP(dev, freq) {
		return
	}
	m.hold = now.Add(6 * time.Hour)
	if command(3, "ubus", "call", "hostapd."+dev, "switch_chan", switchArgs(target)) != nil {
		clockLog("user.warn", "AP channel switch declined; retaining current settings")
	}
}
