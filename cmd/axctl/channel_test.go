package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestChannelSurvey(t *testing.T) {
	freq, s := readSurvey("frequency: 5180 MHz\nchannel active time: 150 ms\nchannel busy time: 40 ms\nfrequency: 5745 MHz [in use]\nnoise: -108 dBm\nchannel active time: 2000000 ms\nchannel busy time: 1300000 ms\nchannel transmit time: 100000 ms\n")
	if freq != 5745 || s[5180].percent(50) != 26 || s[freq].percent(120000) != 63 {
		t.Fatal(freq, s)
	}
	var m channelMonitor
	now := time.Now()
	if m.sample(now, "a", freq, s[freq]) != -1 {
		t.Fatal("initial sample")
	}
	// Do not count our own transmissions as competing traffic.
	if m.sample(now.Add(5*time.Minute), "a", freq, airtime{active: 2300000, busy: 1500000, tx: 200000}) != 50 {
		t.Fatal("delta")
	}
	if m.sample(now.Add(10*time.Minute), "a", freq, s[freq]) != -1 {
		t.Fatal("counter reset")
	}
	if m.sample(now.Add(15*time.Minute), "b", freq, airtime{active: 2300000, busy: 1500000, tx: 200000}) != -1 {
		t.Fatal("configuration changed")
	}
	if m.sample(now.Add(20*time.Minute), "b", 5180, airtime{active: 2600000, busy: 1800000, tx: 200000}) != -1 {
		t.Fatal("AP changed")
	}
	if m.sample(now.Add(40*time.Minute), "b", 5180, airtime{active: 2900000, busy: 2100000, tx: 200000}) != -1 {
		t.Fatal("stale sample")
	}
}

func TestChannelChoice(t *testing.T) {
	s := map[int]airtime{}
	for _, f := range nonDFS {
		s[f] = airtime{active: 150, busy: 30, tx: 0}
	}
	if quieter(5745, 60, s) != 5180 || quieter(5240, 50, s) != 5745 || quieter(5240, 49, s) != 0 || quieter(5500, 95, s) != 0 {
		t.Fatal("invalid 80 MHz choice")
	}
	s[5240] = airtime{active: 150, busy: 80, tx: 0}
	if quieter(5745, 60, s) != 0 {
		t.Fatal("busy secondary")
	}
	delete(s, 5240)
	if quieter(5745, 60, s) != 0 {
		t.Fatal("incomplete survey")
	}
	s[2412] = airtime{active: 150, busy: 60, tx: 0}
	s[2437] = airtime{active: 150, busy: 56, tx: 0}
	if quieter(2462, 55, s) != 0 || quieter(2462, 60, s) != 2437 {
		t.Fatal("2.4 GHz choice")
	}
	for _, freq := range []int{2412, 2437, 2462, 5180, 5745} {
		var p struct {
			Freq, Bandwidth int
			Center          int `json:"center_freq1"`
			Force           bool
		}
		if json.Unmarshal([]byte(switchArgs(freq)), &p) != nil || p.Force || p.Freq != freq || freq < 5000 && (p.Center != freq || p.Bandwidth != 20) || freq > 5000 && (p.Center != freq+30 || p.Bandwidth != 80) {
			t.Fatal("bad CSA", freq, p)
		}
	}
}

func TestChannelPrimary(t *testing.T) {
	for i, f := range nonDFS {
		start, center := 5180, 5775
		if i < 4 {
			start, center = 5745, 5210
		}
		s := map[int]airtime{}
		for _, g := range nonDFS {
			s[g] = airtime{active: 100, busy: 20, noise: -106}
		}
		s[f] = airtime{active: 100, busy: 2, noise: -106}
		if got := quieter(start, 55, s); got != f {
			t.Errorf("picked %d, want %d", got, f)
		}
		var a struct {
			Freq, Bandwidth int
			Center          int `json:"center_freq1"`
			Offset          int `json:"sec_channel_offset"`
			Force           bool
		}
		wantOffset := []int{1, -1, 1, -1, 1, -1, 1, -1}
		if json.Unmarshal([]byte(switchArgs(f)), &a) != nil || a.Freq != f || a.Force || a.Center != center || a.Bandwidth != 80 || a.Offset != wantOffset[i] {
			t.Fatal(a)
		}
	}
	if switchArgs(5500) != "" {
		t.Fatal("unapproved channel")
	}
	s := map[int]airtime{
		5180: {active: 100, busy: 4, noise: -105}, 5200: {active: 100, busy: 30, noise: -105},
		5220: {active: 100, busy: 5, noise: -105}, 5240: {active: 100, busy: 7, noise: -105},
	}
	if quieter(5785, 60, s) != 5220 {
		t.Fatal("noisy 40 MHz partner")
	}
	s[5220] = airtime{active: 100, busy: 5, noise: -92}
	if quieter(5785, 60, s) != 5240 {
		t.Fatal("noisy primary")
	}
	s[5220] = airtime{active: 100, busy: 5}
	if quieter(5785, 60, s) != 5220 {
		t.Fatal("partial noise reports")
	}
}

func TestChannelIntervalGuards(t *testing.T) {
	const bad = "frequency: 5180 MHz [in use]\nchannel active time: 300000 ms\nchannel busy time: 200000 ms\n"
	f, s := readSurvey(bad)
	if s[f].percent(1) >= 0 {
		t.Fatal("missing active channel TX time")
	}
	if f, _ := readSurvey(bad + bad); f != 0 {
		t.Fatal("ambiguous current channel")
	}
	now := time.Now()
	var m channelMonitor
	step := func(i int, clients string, want bool) {
		t.Helper()
		_, scan := m.observe(now.Add(time.Duration(i)*5*time.Minute), "v", 5785, airtime{active: int64(i+1) * 300000, busy: int64(i+1) * 220000}, clients)
		if scan != want {
			t.Fatalf("scan at %d = %v", i, scan)
		}
	}
	step(0, "", false)
	step(1, "", false)
	step(2, "Station ...", false)
	step(3, "", false)
	step(4, "", false)
	step(5, "", true)
	step(7, "", false)
	step(8, "", false)
	step(9, "", true)
	m.hold = now.Add(75 * time.Minute)
	step(10, "", false)
	if m.confirm(0, 5200) || m.candidate != 5200 || !m.hold.IsZero() {
		t.Fatal("first scan")
	}
	if m.confirm(5200, 5240) || m.confirm(5200, 0) || !m.confirm(5200, 5200) {
		t.Fatal("confirmation")
	}
}

func reading(since string, signal, rate, packets, failures int) string {
	return fmt.Sprintf("Station masked (on phy0-ap0)\n inactive time: 15 ms\n tx packets: %d\n tx failed: %d\n signal avg: %d dBm\n tx bitrate: %d.0 MBit/s 80MHz HE-MCS 4\n associated at [boottime]: %ss\n", packets, failures, signal, rate, since)
}

func TestRadioQuality(t *testing.T) {
	prev := readLinks(reading("62.157", -75, 432, 1000, 2))
	for _, tt := range []struct {
		station    string
		weak, loss bool
	}{
		{reading("62.157", -75, 100, 1500, 2), false, false},
		{reading("62.157", -75, 100, 1500, 25), true, true},
		{reading("62.157", -75, 432, 1500, 25), false, true},
		{reading("62.157", -75, 100, 1010, 25), false, false},
		{reading("62.157", -75, 100, 10, 0), false, false},
		{reading("82.157", -76, 100, 1800, 100), false, false},
	} {
		var q radioQuality
		q.compare(prev, readLinks(tt.station))
		if q.Weak != tt.weak || q.Loss != tt.loss {
			t.Errorf("quality %+v for %s", q, tt.station)
		}
	}
	weak := readLinks(reading("1", -81, 100, 100, 0))
	var q radioQuality
	q.compare(weak, weak)
	if !q.Weak || q.Loss {
		t.Fatal(q)
	}
	s := radioSnapshot{"a", 100, q}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), "masked") || !s.fresh(400, "a") || s.fresh(461, "a") || s.fresh(99, "a") || s.fresh(101, "b") {
		t.Fatal("stale snapshot")
	}
}

func TestPowerEvidence(t *testing.T) {
	now := time.Now()
	var m channelMonitor
	for i := range 3 {
		_, scan := m.observe(now.Add(time.Duration(i)*5*time.Minute), "v", 5785, airtime{active: int64(i+1) * 300000, busy: int64(i+1) * 50000}, reading("8", -50, 500, 100*i, 0))
		if scan || m.near != i {
			t.Fatal("dynamic warmup", i, m.near)
		}
	}
	good := reading("8", -59, 300, 230, 0)
	if !closeLinks(m.links, readLinks(good), good, -62, false) {
		t.Fatal("stable link")
	}
	for _, raw := range []string{"", good + good, good + "Station unparsed\n", good + reading("9", -52, 400, 800, 0),
		reading("8", -63, 400, 300, 0), reading("8", -50, 100, 300, 0), reading("9", -50, 500, 230, 0),
		reading("8", -54, 500, 10, 0), reading("8", -54, 500, 230, 1), strings.Replace(good, "15 ms", "90000 ms", 1)} {
		if closeLinks(m.links, readLinks(raw), raw, -62, false) {
			t.Fatal("unsafe reduction", raw)
		}
	}
	w := radioMap{"radio0": {Country: "CN", Band: "5g"}, "ax_wired": {Device: "radio0", Mode: "ap", Network: "lan"}}
	if powerAP(w) != "phy0-ap0" {
		t.Fatal("AP not found")
	}
	w["radio0"] = radioSection{Country: "CN", Band: "5g", TxPower: "19"}
	if powerAP(w) != "" {
		t.Fatal("manual override")
	}
	if setPower("phy0-sta0", 21) == nil || setPower("phy0-ap0", 28) == nil || setPower("phy0-ap0", 1) == nil {
		t.Fatal("power guard")
	}
}

func TestChannelGuard(t *testing.T) {
	r := radioSection{Country: "CN", Channel: "auto", HTMode: "HE20", Band: "2g", Channels: json.RawMessage(`["1","6","11"]`)}
	ap := radioSection{Device: "radio1", Network: "lan", Mode: "ap"}
	w := radioMap{"radio1": r, "default_radio1": ap}
	if autoAP(w) != "phy1-ap0" {
		t.Fatal("no 2g AP")
	}
	w["other"] = radioSection{Device: "radio1", Mode: "sta"}
	if autoAP(w) != "" {
		t.Fatal("shared uplink")
	}
	delete(w, "other")
	for _, change := range []func(*radioSection){
		func(s *radioSection) { s.Channel = "6" }, func(s *radioSection) { s.Disabled = "1" }, func(s *radioSection) { s.AutoTune = "0" },
		func(s *radioSection) { s.Country = "US" }, func(s *radioSection) { s.Channels = json.RawMessage(`["1"]`) },
	} {
		copy := r
		change(&copy)
		w["radio1"] = copy
		if autoAP(w) != "" {
			t.Fatal("modified radio")
		}
	}
}

// tests/radio-control.sh runs this only inside its disposable root.
func TestIsolatedRadio(t *testing.T) {
	if !exists("/.ax-radio-fixture") || exists("/proc/self") {
		t.Skip("requires tests/radio-control.sh")
	}
	t.Setenv("PATH", "/bin")
	t.Run("steady", testSteadyRadio)
	t.Run("uplink", testWireSample)
	t.Run("storage", testRuntimeStore)
	t.Setenv("RADIOS", `{"values":{"radio0":{"country":"CN","band":"5g","channel":"auto","htmode":"HE80","chanlist":["36","40","44","48","149","153","157","161"]},"ax_wired":{"mode":"ap","network":"lan","device":"radio0"}}}`)
	t.Setenv("CLIENTS", "")
	t.Setenv("FAIL_SCAN", "0")
	t.Setenv("JOIN", "")
	now, ver := time.Now(), radioVersion()
	raw := func(i int, fresh bool) string {
		s := fmt.Sprintf("frequency: 5785 MHz [in use]\nchannel active time: %d ms\nchannel busy time: %d ms\nchannel transmit time: 0 ms\n", i*300000, i*210000)
		for _, f := range nonDFS[:4] {
			busy := 40
			if fresh {
				busy = 20 + i
				if f == 5240 {
					busy -= 15
				}
			}
			s += fmt.Sprintf("frequency: %d MHz\nchannel active time: 150 ms\nchannel busy time: %d ms\n", f, busy)
		}
		return s
	}
	for _, scenario := range []string{"scan failed", "stale", "client joined", "clear"} {
		t.Run(scenario, func(t *testing.T) {
			var m channelMonitor
			if scenario == "scan failed" {
				t.Setenv("FAIL_SCAN", "1")
			}
			if scenario == "client joined" {
				t.Setenv("JOIN", "1")
			}
			for i := 1; i <= 4; i++ {
				os.Remove("/scanned")
				t.Setenv("BEFORE", raw(i, false))
				t.Setenv("AFTER", raw(i, scenario != "stale"))
				m.check(now.Add(time.Duration(i)*5*time.Minute), ver, false)
				wantScan := i == 3 || i == 4 && (scenario == "clear" || scenario == "client joined")
				if exists("/scanned") != wantScan || exists("/switched") != (scenario == "clear" && i == 4) {
					t.Fatalf("interval %d, scan %v, switch %v, monitor %+v", i, exists("/scanned"), exists("/switched"), m)
				}
			}
			if scenario == "clear" && (wiredText("/switched") != switchArgs(5240) || m.hold != now.Add(20*time.Minute+6*time.Hour)) {
				t.Fatal("wrong CSA or hold", wiredText("/switched"))
			}
			if q := radioView(); q == nil || !q.Congested || q.Busy != 70 {
				t.Fatal(q)
			}
		})
	}
	w := radioConfig("wireless")
	var p powerControl
	var m channelMonitor
	p.tick(now, w, ver, &m)
	if exists("/power") || exists(powerFile) {
		t.Fatal("default wrote power")
	}
	apply := func(op, mode string) {
		t.Helper()
		if err := changePower("wifi-power"+op, mode); err != nil {
			t.Fatal(err)
		}
	}
	if changePower("wifi-power", "33") == nil || changePower("wifi-power-keep", "24") == nil {
		t.Fatal("unvalidated limit")
	}
	t.Setenv("IGNORE_CAP", "1")
	if changePower("wifi-power", "24") == nil || exists(powerTrial) || exists(powerFile) {
		t.Fatal("driver ignored cap")
	}
	t.Setenv("IGNORE_CAP", "")
	apply("", "24")
	if exists(powerFile) || !strings.HasSuffix(wiredText("/power"), "limit 2400") {
		t.Fatal("bad trial")
	}
	trial := preview()
	trial.Until = bootSeconds() - 1
	if saveJSON(powerTrial, trial) != nil || changePower("wifi-power-keep", "24") == nil {
		t.Fatal("expired trial accepted")
	}
	expirePower()
	if exists(powerTrial) || exists(powerFile) || !strings.HasSuffix(wiredText("/power"), "auto") {
		t.Fatal("timeout restore")
	}
	apply("", "21")
	apply("-keep", "21")
	apply("", "18")
	apply("-cancel", "18")
	if powerMode() != "21" || !strings.HasSuffix(wiredText("/power"), "limit 2100") {
		t.Fatal("cancel restore")
	}
	apply("", "dynamic")
	p.tick(now, w, ver, &m)
	for i := range 3 {
		t.Setenv("CLIENTS", reading("3", -51, 432, 100*i, 0))
		m.observe(now.Add(time.Duration(i)*5*time.Minute), ver, 5785, airtime{active: int64(i+1) * 300000, busy: int64(i+1) * 30000}, os.Getenv("CLIENTS"))
		p.tick(m.when, w, ver, &m)
		if p.limited != (i == 2) {
			t.Fatal("dynamic mode", i, p)
		}
	}
	if !strings.HasSuffix(wiredText("/power"), "limit 2400") {
		t.Fatal("wrong cap")
	}
	t.Setenv("CLIENTS", reading("3", -68, 320, 300, 0))
	p.tick(m.when.Add(time.Minute), w, ver, &m)
	if p.limited || !strings.HasSuffix(wiredText("/power"), "auto") || p.after.Before(m.when.Add(30*time.Minute)) {
		t.Fatal("power not restored")
	}
	if powerMode() != "dynamic" || exists(powerTrial) {
		t.Fatal("runtime adjustment changed preference")
	}
	t.Setenv("CLIENTS", reading("3", -50, 432, 400, 0))
	p.tick(m.when.Add(2*time.Minute), w, ver, &m)
	if p.limited || !strings.HasSuffix(wiredText("/power"), "auto") {
		t.Fatal("lowered power during cooldown")
	}
	for _, cap := range []int{24, 21, 18} {
		want := fmt.Sprintf("dev phy1-ap0 set txpower limit %d", min(cap, 20)*100)
		if setPower("phy1-ap0", cap) != nil || !strings.HasSuffix(wiredText("/power"), want) {
			t.Fatal("2.4 GHz power cap", cap)
		}
	}
}

// Optional read-only fixture. No scans, client identifiers, or changes.
func TestRouterSurvey(t *testing.T) {
	if os.Getenv("AX_SURVEY_READ") != "1" {
		t.Skip("requires configured router")
	}
	dev := autoAP(radioConfig("wireless"))
	if dev == "" {
		t.Fatal("no supported AP")
	}
	var m channelMonitor
	for i := 0; i < 2; i++ {
		raw, e := radioOutput("", "iw", "dev", dev, "survey", "dump")
		f, s := readSurvey(string(raw))
		if e != nil || f == 0 || s[f].percent(50) < 0 {
			t.Fatal("unavailable survey")
		}
		t.Log(dev, f, s[f], s[f].percent(50), idleAP(dev, f))
		if i == 0 {
			m.last = s[f]
			time.Sleep(3 * time.Second)
		} else {
			a, b := s[f], m.last
			t.Log("interval busy %", airtime{active: a.active - b.active, busy: a.busy - b.busy, tx: a.tx - b.tx}.percent(1000))
		}
	}
}
