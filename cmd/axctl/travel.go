package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Only the 5 GHz station competes with the wired hotspot for a radio.
// With a 2.4 GHz station the 5 GHz AP stays up through a route change.
type radioSection struct {
	Country, HTMode                                                                    string
	AutoTune                                                                           string          `json:"ax_optimize"`
	Channels                                                                           json.RawMessage `json:"chanlist"`
	TxPower                                                                            string          `json:"txpower"`
	Band, Device, Mode, Network, Disabled, SSID, Key, Encryption, Channel, Auto, Proto string
	Managed                                                                            string `json:"ax_travel"`
}
type radioMap map[string]radioSection

func radioPlan(w radioMap, n radioMap, wired bool) (map[string]string, string) {
	ap, sta := w["default_radio1"], w["default_radio0"]
	extra := w["ax_wired"]
	// With a dedicated 5 GHz AP the only automatic action is ACS recovery.
	if w["radio0"].Managed == "1" && w["radio0"].Band == "5g" && w["radio0"].Disabled == "0" &&
		sta.Mode == "ap" && sta.Device == "radio0" && sta.Network == "lan" && sta.Disabled == "0" &&
		sta.Encryption == "psk2" && len(sta.Key) >= 8 && extra.Device == "" {
		return map[string]string{}, "radio0"
	}
	if w["radio0"].Band != "5g" || w["radio1"].Band != "2g" ||
		n["wan"].Auto != "1" || n["wwan"].Auto != "1" || n["wan"].Proto != "dhcp" || n["wwan"].Proto != "dhcp" ||
		sta.Device != "radio0" || sta.Mode != "sta" || sta.Network != "wwan" || sta.SSID == "" ||
		ap.Device != "radio1" || extra.Device != "radio0" || ap.Mode != "ap" || extra.Mode != "ap" ||
		ap.Network != "lan" || extra.Network != "lan" || ap.SSID == "" || ap.SSID != extra.SSID ||
		ap.Encryption != "psk2" || extra.Encryption != ap.Encryption || len(ap.Key) < 8 || ap.Key != extra.Key {
		return nil, ""
	}
	for id, s := range w {
		if s.Device != "" && id != "ax_wired" && id != "default_radio0" && id != "default_radio1" && s.Disabled != "1" {
			return nil, ""
		}
	}
	off, on, active := "1", "0", "radio1"
	if wired {
		off, on, active = "0", "1", "radio0"
	}
	changes := map[string]string{}
	for id, v := range map[string]string{"ax_wired": off, "default_radio0": on, "default_radio1": on, "radio1": on, "radio0": "0"} {
		if w[id].Disabled != v {
			changes[id+".disabled"] = v
		}
	}
	return changes, active
}

func wiredDefault(table string) bool { return inspectWAN(table).present }

func cable() (bool, bool) {
	// A down interface can return EINVAL for carrier. A missing route is
	// already sufficient to fall back, independent of that sysfs attribute.
	b, e := os.ReadFile("/proc/net/route")
	if e != nil || !wiredDefault(string(b)) {
		return false, e == nil
	}
	link, ok := linkValue("/sys/class/net/wan/carrier")
	return link == "1", ok
}

// These helpers return small local status reports. Never parse a partial
// response or let a misbehaving child retain the clock's entire heap.
type commandOutput struct{ buf bytes.Buffer }

const outputLimit = 1 << 20

// io.Copy otherwise allocates a 32 KiB buffer even for a tiny ubus reply.
func (o *commandOutput) ReadFrom(r io.Reader) (int64, error) {
	n, err := o.buf.ReadFrom(io.LimitReader(r, int64(outputLimit+1-o.buf.Len())))
	if o.buf.Len() > outputLimit {
		return n, fmt.Errorf("command output too large")
	}
	return n, err
}

func (o *commandOutput) Write(p []byte) (int, error) {
	if len(p) > outputLimit-o.buf.Len() {
		return 0, fmt.Errorf("command output too large")
	}
	return o.buf.Write(p)
}

func radioOutput(stdin, bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, bin, args...)
	c.WaitDelay = time.Second
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var output commandOutput
	c.Stdout = &output
	if err := c.Run(); err != nil {
		return nil, err
	}
	return output.buf.Bytes(), nil
}

func radioConfig(pkg string) radioMap {
	b, e := radioOutput("", "ubus", "call", "uci", "get", fmt.Sprintf(`{"config":"%s"}`, pkg))
	var r struct{ Values radioMap }
	if e != nil || json.Unmarshal(b, &r) != nil {
		return nil
	}
	return r.Values
}

func radioVersion() string {
	return revisionOf("/etc/config/network", "/etc/config/wireless")
}

func settingsIdle(pkgs ...string) bool {
	for _, pkg := range pkgs {
		if exists("/var/run/rpcd/snapshot-files/" + pkg) {
			return false
		}
		pending, _ := filepath.Glob("/var/run/rpcd/uci-*/" + pkg)
		for _, delta := range append(pending, "/tmp/.uci/"+pkg) {
			if f, err := os.Stat(delta); err == nil && f.Size() > 0 {
				return false
			}
		}
	}
	return true
}

func radioUnchanged(ver string, wired bool) bool {
	if !settingsIdle("network", "wireless") || ver != radioVersion() {
		return false
	}
	if now, ok := cable(); !ok || now != wired {
		return false
	}
	return true
}

func applyRadio(changes map[string]string, ver string, wired bool) bool {
	// Use a private UCI delta directory. Never commit an owner's staged edits.
	tmp, e := os.MkdirTemp(run, "radio-")
	if e != nil {
		return false
	}
	defer os.RemoveAll(tmp)
	var batch strings.Builder
	for k, v := range changes {
		fmt.Fprintf(&batch, "set wireless.%s='%s'\n", k, v)
	}
	batch.WriteString("commit wireless\n")
	if !radioUnchanged(ver, wired) {
		return false
	}
	if _, e = radioOutput(batch.String(), "uci", "-q", "-t", tmp, "batch"); e != nil {
		return false
	}
	return command(8, "ubus", "call", "network", "reload") == nil
}

type travelState struct {
	power        powerControl
	wired        bool
	count        int
	next         time.Time
	last         time.Time
	version      string
	healthy      string
	recheck      time.Time
	missed       string
	retried      bool
	promoteAfter time.Time
	hold         time.Duration
}

// Cable flaps can otherwise commit a new AP layout on every bounce. Keep
// the working travel AP during the hold; route metrics already prefer WAN.
// This never delays the fallback to a wireless uplink after a cable loss.
func (t *travelState) fellBack(now time.Time) {
	if now.Sub(t.last) > 15*time.Minute {
		t.hold = 0
	} else {
		t.hold = min(10*time.Minute, max(time.Minute, 2*t.hold))
	}
	t.promoteAfter = now.Add(t.hold)
}

func (t *travelState) ready(now time.Time, wired bool, version string) bool {
	if t.wired != wired || t.version != version {
		t.wired, t.version, t.count, t.missed, t.next = wired, version, 0, "", time.Time{}
		t.healthy = ""
		t.retried = false
	}
	t.count++
	// Wait through contact bounce and transient DHCP changes. Bound radio restarts.
	return t.count >= 3 && !now.Before(t.next) && now.Sub(t.last) >= 15*time.Second
}

// A missing hostapd reply may just mean an ACS scan or a busy ubus. A
// second source must confirm that this dedicated AP really failed setup.
func failedAP(raw []byte, active string) bool {
	var radios map[string]struct {
		Up, Pending, Disabled, Autostart bool
		Failed                           bool `json:"retry_setup_failed"`
	}
	if json.Unmarshal(raw, &radios) != nil {
		return false
	}
	r := radios[active]
	return r.Autostart && !r.Up && !r.Pending && !r.Disabled && r.Failed
}

func apEnabled(active string) bool {
	b, err := radioOutput("", "ubus", "call", "hostapd.phy"+active[5:]+"-ap0", "get_status")
	var status struct{ Status string }
	return err == nil && json.Unmarshal(b, &status) == nil && status.Status == "ENABLED"
}

func (t *travelState) tick(now time.Time, m *channelMonitor, sample wireSample) {
	wired := sample.wired
	if !sample.known {
		t.count = 0
		t.healthy = ""
		return
	}
	ver := radioVersion()
	if !t.ready(now, wired, ver) {
		return
	}
	f, e := tryLock(run + "/lock")
	if e != nil {
		return
	}
	defer f.Close()
	// Remember only the AP identifier. Still verify liveness each minute.
	// A failed check, power adjustment or configuration change needs a fresh
	// plan before any action. Never retain credentials between checks.
	if id := t.healthy; id != "" && now.Before(t.recheck) && powerMode() == "auto" &&
		!exists(powerTrial) && !exists(run+"/ap-paused/"+id) && policy().Hotspot.active(now) &&
		settingsIdle("network", "wireless") && apEnabled(id) {
		t.next = now.Add(time.Minute)
		return
	}
	t.healthy = ""
	w := radioConfig("wireless")
	if w == nil {
		t.next = now.Add(6 * time.Second)
		return
	}
	t.next = now.Add(time.Minute)
	t.power.tick(now, w, ver, m)
	var n radioMap
	if _, managed := w["ax_wired"]; managed {
		n = radioConfig("network")
		if n == nil {
			t.next = now.Add(6 * time.Second)
			return
		}
	} else if w["radio0"].Managed != "1" {
		return
	}
	changes, active := radioPlan(w, n, wired)
	if active == "" {
		return
	}
	layout := len(changes) > 0
	if layout && wired && now.Before(t.promoteAfter) {
		t.next = t.promoteAfter
		return
	}
	if !layout {
		if !policy().Hotspot.active(now) || w[active].Channel != "auto" || exists(run+"/ap-paused/"+active) {
			t.missed, t.retried = "", false
			return
		}
		if apEnabled(active) {
			t.missed, t.retried = "", false
			if t.power.mode == "" && !exists(powerTrial) && settingsIdle("network", "wireless") && ver == radioVersion() {
				t.healthy, t.recheck = active, now.Add(5*time.Minute)
			}
			return
		}
		radios, err := radioOutput("", "ubus", "call", "network.wireless", "status")
		if err != nil || !failedAP(radios, active) || !radioUnchanged(ver, wired) || portalActive() {
			t.missed = ""
			return
		}
		for _, iface := range w {
			if iface.Device == active && iface.Disabled != "1" && (iface.Mode != "ap" || iface.Network != "lan") {
				return
			}
		}
		if t.missed != active {
			t.missed = active
			t.next = now.Add(30 * time.Second)
			return
		}
		// Retry just the failed radio in RAM before committing any change.
		// Even a failed ubus call must not trigger a persistent fallback.
		if !t.retried {
			t.last, t.missed = now, ""
			t.retried = command(8, "ubus", "call", "network.wireless", "up", fmt.Sprintf(`{"device":"%s"}`, active)) == nil
			if !t.retried {
				t.next = now.Add(5 * time.Minute)
			}
			return
		}
		if autoAP(w) == "" {
			return
		}
		changes[active+".channel"] = map[string]string{"radio0": "36", "radio1": "1"}[active]
		clockLog("user.warn", "Automatic AP unavailable; trying a fixed channel")
	}
	if !applyRadio(changes, ver, wired) {
		t.last = now
		t.next = now.Add(time.Minute)
		return
	}
	if layout && !wired {
		t.fellBack(now)
	}
	t.last = now
	if s := policy(); s.valid() && clockReady(now) && !s.Hotspot.open(now) {
		command(8, "/usr/libexec/ax-ap", "down")
	}
}
func travelLoop() {
	var t travelState
	var monitor channelMonitor
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	next := time.Now().Add(time.Minute)
	var expiry time.Time
	for now := range ticker.C {
		// Reuse only this tick's observation. Changes still recheck the
		// live route and carrier under the configuration lock.
		var sample wireSample
		_ = sample.sync("tick", "", "")
		if !now.Before(expiry) {
			expirePower()
			expiry = now.Add(10 * time.Second)
		}
		t.tick(now, &monitor, sample)
		if !now.Before(next) && t.count >= 3 {
			next = now.Add(5 * time.Minute)
			monitor.check(now, t.version, t.wired)
		}
	}
}
