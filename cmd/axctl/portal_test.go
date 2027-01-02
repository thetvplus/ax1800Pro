package main

import (
	"net/netip"
	"strings"
	"testing"
)

func TestWiFiAuthorization(t *testing.T) {
	const link = "phy0-sta0/010200C0/10/7/2"
	const status = "Connected to 02:00:00:00:00:09 (on phy0-sta0)\nSSID: test"
	token, idx := wifiIdentity(link, status, "boot")
	if idx != 7 || len(token) != 64 {
		t.Fatal("no valid identity")
	}
	for _, change := range [][3]string{
		{link, status, "next"}, {link, status, ""},
		{link, strings.Replace(status, ":09", ":08", 1), "boot"},
		{link + "1", status, "boot"}, {strings.Replace(link, "/7/", "/9/", 1), status, "boot"},
		{strings.Replace(link, "0102", "0103", 1), status, "boot"},
	} {
		if actual, _ := wifiIdentity(change[0], change[1], change[2]); actual == token {
			t.Fatal("carried authorization to another network")
		}
	}
	for _, bad := range []string{"wan/010200C0/5/7/2", "phy0-sta0/010200C0/10/7/", "phy0-sta0/010200C0/10/0/2"} {
		if tok, _ := wifiIdentity(bad, status, "boot"); tok != "" {
			t.Fatal("accepted an invalid interface")
		}
	}
	for _, s := range []string{"Not connected.", "Connected to 00:00:00:00:00:00", "Connected to ff:ff:ff:ff:ff:ff"} {
		if tok, _ := wifiIdentity(link, s, "boot"); tok != "" {
			t.Fatal("invalid BSSID")
		}
	}
	const normal = `meta mark != 0x000018a1 counter packets 0 bytes 0 jump reject_to_axpublic comment "!fw4: AX-WWAN-private"`
	if !managedWiFiRule(normal) || managedWiFiRule(strings.Replace(normal, "!=", "==", 1)) || managedWiFiRule(strings.Replace(normal, "jump", "\njump", 1)) {
		t.Fatal("firewall ownership")
	}
	raw := []byte(`{"up":true,"l3_device":"phy0-sta0","dns-server":["127.0.0.1","192.168.2.1","192.0.2.1"]}`)
	lan := netip.MustParsePrefix("192.168.2.1/24")
	dnsIP := resolverOn(raw, lan, "phy0-sta0")
	if dnsIP.String() != "192.0.2.1" || resolverOn(raw, lan, "wan").IsValid() {
		t.Fatal("wrong resolver")
	}
	for remaining, want := range map[int64]string{600: "timeout 40s", 7: "timeout 7s"} {
		rules := wifiRules(netip.MustParseAddr("192.168.2.2"), "02:00:00:00:00:04", idx, dnsIP, remaining)
		if strings.Count(rules, want) != 2 || !strings.Contains(rules, "wifi_dev { 7 ") || !strings.Contains(rules, "dnat ip to 192.0.2.1") {
			t.Fatal("lease not bounded")
		}
	}
}
