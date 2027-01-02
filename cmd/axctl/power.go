package main

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

const powerFile = data + "/wifi-power"
const powerTrial = run + "/power-trial.json"

var powerErr = errors.New("请检查热点是否开启、是否独占无线设备，以及无线参数中是否已指定功率")

func powerMode() string {
	b, _ := os.ReadFile(powerFile)
	switch string(b) {
	case "dynamic", "24", "21", "18":
		return string(b)
	}
	return "auto"
}

func powerAP(w radioMap) string {
	dev := dedicatedAP(w)
	if dev == "" || w["radio"+dev[3:4]].TxPower != "" {
		return ""
	}
	return dev
}

// Leave regulatory, calibration and hardware limits in charge. Never set
// fixed power or change the whole PHY, which can become a station on travel.
func setPower(dev string, dbm int) error {
	if dev != "phy0-ap0" && dev != "phy1-ap0" {
		return powerErr
	}
	if dbm == 0 {
		return command(2, "iw", "dev", dev, "set", "txpower", "auto")
	}
	if dbm < 15 || dbm > 24 {
		return powerErr
	}
	if dev == "phy1-ap0" {
		dbm = min(dbm, 20)
	}
	if command(2, "iw", "dev", dev, "set", "txpower", "limit", strconv.Itoa(dbm*100)) != nil {
		return powerErr
	}
	if got := currentPower(dev); got <= 0 || got > dbm {
		return powerErr
	}
	return nil
}

func currentPower(dev string) int {
	out, err := radioOutput("", "iw", "dev", dev, "info")
	if err == nil {
		for line := range strings.SplitSeq(string(out), "\n") {
			f := strings.Fields(line)
			if len(f) == 3 && f[0] == "txpower" && f[2] == "dBm" {
				if n, err := strconv.ParseFloat(f[1], 64); err == nil && n >= 1 && n <= 40 {
					return int(n)
				}
			}
		}
	}
	return 0
}

type powerPreview struct {
	Dev, Mode, Version string
	Until              int64
}

func preview() powerPreview {
	var p powerPreview
	b, _ := os.ReadFile(powerTrial)
	_ = json.Unmarshal(b, &p)
	return p
}

func cancelPower() error {
	w := radioConfig("wireless")
	if w == nil {
		return powerErr // retain the marker and retry if ubus was busy
	}
	if dev := powerAP(w); dev != "" && dev == preview().Dev {
		n, _ := strconv.Atoi(powerMode())
		if setPower(dev, n) != nil {
			return powerErr
		}
	}
	return removeSetting(powerTrial)
}

// Called under the normal configuration lock. Only a second authenticated
// request may persist a manual cap. A lost connection leaves a RAM-only trial.
func changePower(op, mode string) error {
	if op == "wifi-power-cancel" {
		return cancelPower()
	}
	old := powerMode()
	ver := radioVersion()
	dev := powerAP(radioConfig("wireless"))
	if dev == "" || !settingsIdle("network", "wireless") || portalActive() || ver != radioVersion() {
		return powerErr
	}
	now := bootSeconds()
	if op == "wifi-power-keep" {
		p := preview()
		if p.Dev != dev || p.Version != ver || p.Mode != mode || p.Until <= now || now <= 0 {
			return staleErr
		}
		limit, _ := strconv.Atoi(mode)
		if got := currentPower(dev); got <= 0 || got > limit {
			_ = cancelPower()
			return powerErr
		}
		if err := save(powerFile, []byte(mode)); err != nil {
			return err
		}
		return removeSetting(powerTrial)
	}
	if exists(powerTrial) {
		return busyErr
	}
	if mode == old {
		return nil
	}
	switch mode {
	case "auto", "dynamic":
		if setPower(dev, 0) != nil {
			return powerErr
		}
		if err := save(powerFile, []byte(mode)); err != nil {
			n, _ := strconv.Atoi(old)
			_ = setPower(dev, n)
			return err
		}
	case "24", "21", "18":
		if now <= 0 || command(2, "/etc/init.d/axclock", "running") != nil {
			return powerErr
		}
		if err := saveJSON(powerTrial, powerPreview{dev, mode, ver, now + 60}); err != nil {
			return err
		}
		cap, _ := strconv.Atoi(mode)
		if setPower(dev, cap) != nil {
			_ = cancelPower()
			return powerErr
		}
	default:
		return powerErr
	}
	return nil
}

func expirePower() {
	if !exists(powerTrial) {
		return
	}
	f, err := tryLock(run + "/lock")
	if err != nil {
		return
	}
	defer f.Close()
	if now := bootSeconds(); now == 0 || now >= preview().Until {
		_ = cancelPower()
	}
}

type powerControl struct {
	device, mode, version string
	limited               bool
	after                 time.Time
}

// The normal travel check already has the configuration and lock. A new
// interface gets the saved preference once. No command in default mode.
func (p *powerControl) tick(now time.Time, w radioMap, ver string, m *channelMonitor) {
	mode := powerMode()
	if mode == "auto" || exists(powerTrial) {
		*p = powerControl{}
		return
	}
	dev := powerAP(w)
	if dev == "" || !settingsIdle("network", "wireless") || radioVersion() != ver {
		return
	}
	ifindex, err := os.ReadFile("/sys/class/net/" + dev + "/ifindex")
	if err != nil {
		return
	}
	id := dev + string(ifindex)
	if p.device != id || p.version != ver || p.mode != mode {
		n, _ := strconv.Atoi(mode)
		if setPower(dev, n) == nil {
			*p = powerControl{device: id, mode: mode, version: ver, after: now.Add(10 * time.Minute)}
		}
		return
	}
	if mode != "dynamic" {
		return
	}
	near := m.near >= 2 && m.version == ver && now.Sub(m.when) < 6*time.Minute && !portalActive()
	if !p.limited && (!near || now.Before(p.after)) {
		return
	}
	// Only when lowering or already limited, recheck all clients locally.
	// Movement, a new client, or missing telemetry returns to driver power.
	if near {
		raw, err := radioOutput("", "iw", "dev", dev, "station", "dump")
		near = err == nil && closeLinks(m.links, readLinks(string(raw)), string(raw), -62, false)
	}
	if near == p.limited {
		return
	}
	if p.limited {
		if setPower(dev, 0) == nil {
			p.limited, p.after = false, now.Add(30*time.Minute)
		}
		return
	}
	base := currentPower(dev)
	p.after = now.Add(30 * time.Minute)
	if base >= 18 && base <= 27 && (dev != "phy1-ap0" || base <= 23) {
		p.limited = true
		if setPower(dev, base-3) != nil && setPower(dev, 0) == nil {
			p.limited = false
		}
	}
}
