package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestClockWarnings(t *testing.T) {
	var w clockWarnings
	start := time.Unix(1800000000, 0)
	if !w.allow("dns", start) || w.allow("dns", start) || !w.allow("ap", start) {
		t.Fatal("distinct failures must be reported immediately")
	}
	for minute := 1; minute < 30; minute++ {
		if w.allow("dns", start.Add(time.Duration(minute)*time.Minute)) {
			t.Fatal("duplicate warning", minute)
		}
	}
	if !w.allow("dns", start.Add(30*time.Minute)) || !w.allow("dns", start.Add(-time.Hour)) {
		t.Fatal("long-lived fault or clock correction lost")
	}
}

func TestClockBoundaries(t *testing.T) {
	mon := time.Date(2026, 12, 28, 0, 0, 0, 0, beijing)
	for _, tc := range []struct {
		s          slot
		hour, next int
		open       bool
	}{
		{slot{1, "22:00", "06:00"}, 21, 22, false},
		{slot{1, "22:00", "06:00"}, 22, 30, true},
		{slot{1, "22:00", "06:00"}, 30, 190, false},
		{slot{64, "22:00", "06:00"}, 0, 6, true},
		{slot{96, "08:00", "08:00"}, 120, 168, true},
		{slot{31, "00:00", "00:00"}, 119, 120, true},
		{slot{127, "00:00", "00:00"}, 7, 0, true},
		{slot{}, 0, 0, true},
	} {
		now := mon.Add(time.Duration(tc.hour) * time.Hour).UTC()
		var want int64
		if tc.next > 0 {
			want = mon.Add(time.Duration(tc.next) * time.Hour).Unix()
		}
		if tc.s.open(now) != tc.open || tc.s.nextChange(now) != want {
			t.Fatalf("wrong boundary %+v", tc)
		}
	}
}

func TestClockStartupAndCorruptSchedule(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if clockUsable(time.Unix(0, 0), true, time.Hour) || clockUsable(now, false, 119*time.Second) ||
		!clockUsable(now, true, 0) || !clockUsable(now, false, 2*time.Minute) {
		t.Fatal("boot grace period")
	}
	file := t.TempDir() + "/schedule.json"
	if s, ok := readPolicy(file); !ok || !s.Drive.active(time.Unix(0, 0)) {
		t.Fatal("unscheduled service blocked")
	}
	if s, ok := decodeSchedule(marshal(schedule{})); !ok || s != (schedule{}) {
		t.Fatal("explicitly unrestricted schedule must round trip")
	}
	for _, raw := range []string{"null", "{", "{}", "{\"Proxy\":{\"Days\":1}}",
		`{"Drive":null,"Hotspot":{"Days":0},"Proxy":{"Days":0}}`,
		`{"Drive":{"Days":0},"Hotspot":{"Days":0},"Proxy":{"Days":null}}`} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		s, ok := readPolicy(file)
		if ok || s.Drive.active(now) || s.Proxy.active(now) {
			t.Fatal("corruption opened a restricted service")
		}
	}
}

func TestFailedStartsAndStops(t *testing.T) {
	path := t.TempDir() + "/proxy.json"
	p := sampleProfile(t)
	p.Enabled = true
	if err := saveJSON(path, p); err != nil {
		t.Fatal(err)
	}
	var c proxyClock
	start := time.Now()
	check := func(seconds int, open, configured, missing, pending, want bool) {
		t.Helper()
		_, act := c.nextProxy(path, start.Add(time.Duration(seconds)*time.Second), open, configured, missing, pending)
		if act != want {
			t.Fatalf("unexpected proxy action at %d", seconds)
		}
	}
	check(0, true, false, false, false, true)
	check(5, true, false, false, true, false)
	check(60, true, false, false, true, true)
	check(120, true, false, false, true, false)
	check(121, false, true, false, true, true)
	check(122, true, true, true, false, false)
	check(152, true, true, true, false, true)
	check(153, true, true, false, true, true)
	check(154, true, true, true, false, false)
	p.Enabled = false
	if err := saveJSON(path, p); err != nil {
		t.Fatal(err)
	}
	check(155, true, true, true, false, true)
	check(220, true, false, false, false, false)
}

func TestServiceRetry(t *testing.T) {
	var r retryDelay
	now := time.Now()
	due := func(sec int, failed bool) bool {
		return r.due(now.Add(time.Duration(sec)*time.Second), failed, 30*time.Second)
	}
	if due(0, true) || due(29, true) || !due(30, true) || due(89, true) || !due(90, true) || due(209, true) || !due(210, true) {
		t.Fatal("recovery timing")
	}
	for i := range 8 {
		due(2000+i*1000, true)
	}
	if r.delay != 15*time.Minute || due(11000, false) || due(11001, true) || !due(11031, true) {
		t.Fatal("cap or reset")
	}
	if r.due(now, false, 0) || !r.due(now, true, 0) {
		t.Fatal("drive recovery should start immediately")
	}
}

func TestUpdateNeedsUplink(t *testing.T) {
	local := "br-lan 0002A8C0 00000000 0001 0 0 0 00FFFFFF\n"
	for _, input := range []string{
		"", local, local + "wan 00000000 00000000 0000 0 0 5 00000000\n",
		"lo 00000000 00000000 0001 0 0 0 00000000",
		"wan 00000000 00000000 0201 0 0 5 00000000",
		"wan 00000000 bad 0003 0 0 5 00000000",
		"wan 00000000 00000000 0001 0 0 x 00000000",
	} {
		if routeIdentity(input, nil) != "" {
			t.Fatalf("unexpected default route in %q", input)
		}
	}
}

func TestProbeUplinkChanges(t *testing.T) {
	const wan = "wan 00000000 0101A8C0 0003 0 0 5 00000000\n"
	const wifi = "phy0-sta0 00000000 0101A8C0 0003 0 0 10 00000000\n"
	const dev = "/sys/class/net/wan/"
	const routes = "/proc/net/route"
	files := map[string]string{dev + "carrier": "1", dev + "carrier_changes": "7", routes: wifi + wan}
	read := func(path string) string { return files[path] }
	first := probeUplink(read)
	files[routes] = wan + wifi
	if first == "" || first != probeUplink(read) || routeIdentity(files[routes], nil) != "wan/0101A8C0/5" {
		t.Fatal("route order changed the preferred uplink")
	}
	files[dev+"carrier"] = "0"
	if probeUplink(read) != "" {
		t.Fatal("using disconnected cable")
	}
	files["/sys/class/net/phy0-sta0/carrier"] = "1"
	if got := probeUplink(read); !strings.HasPrefix(got, "phy0-sta0/") {
		t.Fatal("standby not detected", got)
	}
	files[dev+"carrier"], files[dev+"carrier_changes"] = "1", "9"
	if probeUplink(read) == first {
		t.Fatal("cable reconnected during probe")
	}
	files[routes] = wifi
	if got := probeUplink(read); got == first || got == "" {
		t.Fatal("handover to wireless")
	}
	delete(files, routes)
	if probeUplink(read) != "" {
		t.Fatal("missing default route")
	}
}
