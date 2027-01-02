package main

import (
	"net/netip"
	"strings"
	"testing"
)

const wanRoutes = "wan 00000000 0101A8C0 0003 0 0 5 00000000\nwan 0001A8C0 00000000 0001 0 0 5 00FFFFFF\n"
const wanNeighbor = "192.168.1.1 0x1 0x2 02:01:02:03:04:05 * wan\n"

func identifyWired(routes, arp, generation string) wiredLink {
	return inspectWAN(routes).identify(arp, generation)
}

func TestWiredHomeIdentity(t *testing.T) {
	home := identifyWired(wanRoutes, wanNeighbor, "boot 6 1")
	if home.Gateway != "192.168.1.1" || len(home.Profile) != 64 || len(home.Token) != 64 || home.Token == home.Profile {
		t.Fatal(home)
	}
	changed := []wiredLink{
		identifyWired(wanRoutes, strings.Replace(wanNeighbor, "04:05", "04:06", 1), "boot 6 1"),
		identifyWired(strings.ReplaceAll(wanRoutes, "0101A8C0", "0201A8C0"), strings.Replace(wanNeighbor, "1.1 ", "1.2 ", 1), "boot 6 1"),
		identifyWired(strings.Replace(wanRoutes, "00FFFFFF", "0000FFFF", 1), wanNeighbor, "boot 6 1"),
	}
	for _, v := range changed {
		if v.Profile == "" || v.Profile == home.Profile || v.Token == home.Token {
			t.Fatal("different networks matched", v)
		}
	}
	state := wiredState{Link: home.Token, Since: 10}
	if state.stable(home, 12) || !state.stable(home, 13) {
		t.Fatal("unstable home")
	}
	for _, epoch := range []string{"boot 6 3", "new-boot 6 1", "boot 7 1"} {
		v := identifyWired(wanRoutes, wanNeighbor, epoch)
		if v.Profile != home.Profile || v.Token == home.Token || state.stable(v, 20) {
			t.Fatal("previous link grant reused")
		}
	}
}

func TestWiredUnknownStaysIsolated(t *testing.T) {
	for _, routes := range []string{wanRoutes + wanRoutes,
		strings.Replace(wanRoutes, "0101A8C0", "invalid", 1) + wanRoutes,
		strings.Replace(wanRoutes, "0101A8C0", "00000000", 1) + wanRoutes} {
		route := inspectWAN(routes)
		if !route.present || route.gateway.IsValid() || route.identify(wanNeighbor, "boot") != (wiredLink{}) {
			t.Fatal("ambiguous route must keep service without granting access")
		}
	}
	for _, arp := range []string{"", strings.Replace(wanNeighbor, "wan", "br-lan", 1), strings.Replace(wanNeighbor, "0x2", "0x0", 1),
		strings.Replace(wanNeighbor, "02:", "03:", 1), "192.168.1.1 0x1 0x2 00:00:00:00:00:00 * wan\n"} {
		if v := identifyWired(wanRoutes, arp, "boot"); v != (wiredLink{}) {
			t.Fatal("bad neighbor", v)
		}
	}
	for _, routes := range []string{"", wanRoutes + wanRoutes, strings.ReplaceAll(wanRoutes, "wan", "wwan"),
		strings.Replace(wanRoutes, "0003", "0002", 1), strings.Replace(wanRoutes, "00FFFFFF", "00FF00FF", 1),
		strings.Replace(wanRoutes, "0001A8C0", "0002A8C0", 1), strings.Replace(wanRoutes, "0101A8C0", "ZZ", 1)} {
		if v := identifyWired(routes, wanNeighbor, "boot"); v != (wiredLink{}) {
			t.Fatal("untrusted route", v)
		}
	}
	if (wiredState{Since: 1}).stable(wiredLink{}, 50) {
		t.Fatal("empty token")
	}
}

func TestPortalResolver(t *testing.T) {
	lan := netip.MustParsePrefix("192.168.33.1/24")
	raw := `{"up":true,"l3_device":"wan","dns-server":["::1","127.0.0.1","0.0.0.0","192.168.33.1","10.0.0.1","8.8.8.8"]}`
	if got := portalResolver([]byte(raw), lan); got.String() != "10.0.0.1" {
		t.Fatal(got)
	}
	for _, bad := range []string{"{}", strings.Replace(raw, "wan", "wwan", 1), strings.Replace(raw, "true", "false", 1),
		`{"up":true,"l3_device":"wan","dns-server":["192.168.33.2","224.0.0.1","1.1.1.1\nflush ruleset"]}`} {
		if got := portalResolver([]byte(bad), lan); got.IsValid() {
			t.Fatal(got)
		}
	}
}
