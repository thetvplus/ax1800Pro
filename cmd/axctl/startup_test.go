package main

import (
	"testing"
	"time"
)

func TestProxyBootModes(t *testing.T) {
	dir := t.TempDir()
	path, choice := dir+"/current.json", dir+"/proxy-start"
	if startupMode(choice) != "last" {
		t.Fatal("existing devices must keep last switch")
	}
	if p, e := bootProfile(path, "auto"); e != nil || p.Enabled {
		t.Fatal("empty profile must stay off")
	}
	for _, mode := range []string{"last", "auto", "manual"} {
		for _, on := range []bool{false, true} {
			old := sampleProfile(t)
			old.Enabled = on
			if saveJSON(path, old) != nil || saveStartup(choice, mode) != nil || startupMode(choice) != mode {
				t.Fatal("save")
			}
			before := revisionOf(path)
			p, err := bootProfile(path, startupMode(choice))
			want := mode == "auto" || mode == "last" && on
			saved, e := load(path)
			if err != nil || e != nil || p.Enabled != want || !sameProfile(saved, p) {
				t.Fatalf("%s %v: %v", mode, on, err)
			}
			if (before == revisionOf(path)) != (want == on) {
				t.Fatal("unnecessary write or state lost")
			}
			p.Enabled = on
			if !sameProfile(p, old) {
				t.Fatal("mode changed unrelated fields")
			}
		}
	}
	if saveStartup(choice, "unexpected") == nil || startupMode(choice) != "manual" {
		t.Fatal("invalid option")
	}
}
func TestProxyBootGate(t *testing.T) {
	var g stableRoute
	now := time.Unix(1900000000, 0)
	route := routeIdentity("wan 00000000 0100000A 0003 0 0 5 00000000\n", nil)
	other := routeIdentity("wwan 00000000 0200000A 0003 0 0 10 00000000\n", nil)
	if route == "" || other == route || routeIdentity("lo 00000000 00000000 0001 0 0 0 00000000", nil) != "" {
		t.Fatal("route parsing")
	}
	for _, step := range []struct {
		sec          int
		route        string
		valid, ready bool
	}{
		{0, route, true, false}, {4, route, true, false}, {5, other, true, false}, {10, other, false, false}, {15, other, true, false}, {20, other, true, true}, {25, "", true, false}, {30, route, true, false}, {35, route, true, true},
	} {
		if g.sample(now.Add(time.Duration(step.sec)*time.Second), step.route, step.valid) != step.ready {
			t.Errorf("wrong startup gate at %d", step.sec)
		}
	}
}

func TestBootParallelReadiness(t *testing.T) {
	var g stableRoute
	base := time.Unix(1900000000, 0)
	calls := 0
	for _, step := range []struct {
		sec                       int
		link                      string
		synced, memory, dns, want bool
	}{
		{0, "wan/1", false, true, true, false},
		{5, "wan/1", false, true, true, false},
		{10, "wan/1", false, true, true, false},
		{15, "wan/1", true, true, true, true},
		{20, "wan/2", true, true, true, false}, // same gateway, cable replugged
		{25, "wan/2", true, true, false, false},
		{30, "wan/2", true, true, true, false},
		{35, "wan/2", true, false, true, false},
		{40, "wan/2", true, true, true, false},
		{45, "wan/2", true, true, true, true},
	} {
		if g.bootReady(base.Add(time.Duration(step.sec)*time.Second), step.link, step.synced, step.memory, func() bool {
			calls++
			return step.dns
		}) != step.want {
			t.Fatalf("wrong boot decision at %d", step.sec)
		}
		if step.sec == 15 && calls != 2 {
			t.Fatalf("want only initial and final local DNS checks; got %d", calls)
		}
	}
}

func TestBootNTPStep(t *testing.T) {
	const epoch = 1900000000
	for _, tc := range []struct {
		name, stamp string
		age, up     int64
		want        bool
	}{
		{"first step", "28 1900000000\n", 6, 35, true},
		{"not settled", "28 1900000000", 1, 30, false},
		{"no event", "", 6, 35, false},
		{"partial", "28 ", 6, 35, false},
		{"invalid uptime", "-1 1900000000", 6, 5, false},
		{"invalid wall time", "28 10", 16 - epoch, 35, false},
		{"wall clock jumped ahead", "28 1900000000", 90, 35, false},
		{"wall clock went back", "28 1900000000", 3, 44, false},
		{"event in future", "28 1900000000", -3, 32, false},
		{"wrong boot", "55 1900000000", 4, 35, false},
		{"stale", "28 1900000000", 125, 154, false},
	} {
		if got := validNTPStep(time.Unix(epoch+tc.age, 0), tc.up, tc.stamp); got != tc.want {
			t.Errorf("%s: got %t", tc.name, got)
		}
	}
}

func TestBootStepBeforeStratum(t *testing.T) {
	// A clock step at 28s, followed by OpenWrt's stratum marker at 90s.
	// Replay the existing five-second scheduler and a replug during boot.
	for _, replug := range []bool{false, true} {
		var g stableRoute
		dnsChecks := 0
		for up := int64(24); up <= 94; up += 5 {
			now := time.Unix(1900000000+up-28, 0)
			link, want, calls := "wan/1", int64(34), 2
			if replug && up >= 34 {
				link, want, calls = "wan/2", 39, 3
			}
			regular := clockUsable(now, up >= 90, time.Duration(up)*time.Second)
			early := validNTPStep(now, up, "28 1900000000")
			if g.bootReady(now, link, regular || early, true, func() bool {
				dnsChecks++
				return true
			}) {
				if up != want || regular || dnsChecks != calls {
					t.Fatalf("replug=%v, started at %d, standard clock=%v, DNS checks=%d", replug, up, regular, dnsChecks)
				}
				break
			}
			if up >= want {
				t.Fatal("missed confirmed NTP step")
			}
		}
	}
}

// Simulate LAN setup restarting dnsmasq between two boot checks. The
// observed Hosts reload took less than two scheduler ticks.
func TestBootDNSReload(t *testing.T) {
	var g stableRoute
	var checks []int
	for up := 24; up <= 44; up += 5 {
		now := time.Unix(1900000000+int64(up)-25, 0)
		clock := validNTPStep(now, int64(up), "25 1900000000")
		ok := g.bootReady(now, "wan/1", clock, true, func() bool {
			checks = append(checks, up)
			return up == 24 || up >= 37
		})
		if ok != (up == 44) {
			t.Fatalf("uptime %d: ready=%v, local DNS checks=%v", up, ok, checks)
		}
	}
	if len(checks) != 4 || checks[2] != 39 {
		t.Fatalf("expected two fresh confirmations: %v", checks)
	}
}

func TestBootFlakyDNSBackoff(t *testing.T) {
	var g stableRoute
	now := time.Now()
	calls := 0
	for sec := 0; sec <= 35; sec += 5 {
		if g.bootReady(now.Add(time.Duration(sec)*time.Second), "wan", true, true, func() bool {
			calls++
			return calls%2 == 1
		}) {
			t.Fatal("alternating DNS failures must keep the guard")
		}
	}
	if calls != 4 {
		t.Fatalf("short retry must be used only once: %d checks", calls)
	}
}
