package main

import (
	"encoding/json"
	"net/netip"
	"strings"
	"time"
)

// Sample only local state on the existing scheduler. A wake from a settings
// change or a slow NTP server must not create extra samples. Require the same
// fault twice, at least a minute apart. No counters are saved on the overlay.
type localCheck struct {
	next  time.Time
	fault string
	retry retryDelay
}

func (c *localCheck) tick(now time.Time, period time.Duration, inspect func() string, repair func(string) bool) {
	if now.Before(c.next) {
		return
	}
	c.next = now.Add(period)
	key := inspect()
	if key != c.fault {
		c.fault, c.retry = key, retryDelay{}
	}
	if key == "" {
		return
	}
	c.next = now.Add(time.Minute)
	if !c.retry.due(now, true, time.Minute) {
		return
	}
	if repair(key) {
		*c = localCheck{next: now.Add(period)}
	}
}

type localHealth struct{ dns, wan, guard localCheck }

func portalActive() bool {
	return wiredStateNow().LoginUntil > bootSeconds()
}

func dnsFault() string {
	if dnsReady() {
		return ""
	}
	return revisionOf("/etc/config/dhcp", "/etc/config/network", dns)
}

func managedResolver(raw []byte) bool {
	var c struct{ Values map[string]map[string]any }
	if json.Unmarshal(raw, &c) != nil {
		return false
	}
	count := 0
	for _, v := range c.Values {
		if v[".type"] != "dnsmasq" {
			continue
		}
		count++
		if v["port"] != nil && v["port"] != "53" || v["interface"] != nil || v["notinterface"] != nil ||
			v["listen_address"] != nil || v["nohosts"] == "1" || v["disabled"] == "1" {
			return false
		}
	}
	return count == 1
}

func healDNS(key string) bool {
	if command(3, "/etc/init.d/dnsmasq", "enabled") != nil {
		return false
	}
	raw, err := radioOutput("", "/bin/ubus", "call", "uci", "get", `{"config":"dhcp"}`)
	if err != nil || !managedResolver(raw) || !settingsIdle("network", "dhcp") || dnsFault() != key {
		return false
	}
	if restartDNS() != nil {
		clockLog("user.warn", "Local DNS recovery failed; backing off")
		return false
	}
	return true
}

// Never infer a broken uplink from a remote website or proxy node. Check
// netifd's own default route against the kernel and existing ARP traffic.
func badLease(status []byte, routes, failed string) bool {
	var s struct {
		Up, Pending, Available, Autostart bool
		Device, Proto                     string
		Metric                            int
		Table                             string `json:"ip4table"`
		L3                                string `json:"l3_device"`
		Route                             []struct {
			Target, Nexthop string
			Mask            *int
			Table           json.RawMessage
		}
	}
	if json.Unmarshal(status, &s) != nil || !s.Up || s.Pending || !s.Available || !s.Autostart ||
		s.Device != "wan" || s.L3 != "wan" || s.Proto != "dhcp" || s.Metric != 5 || s.Table != "" || !strings.HasPrefix(routes, "Iface") {
		return false
	}
	found := false
	for line := range strings.Lines(routes) {
		f := strings.Fields(line)
		if len(f) >= 8 && f[0] == "wan" && f[1] == "00000000" && f[7] == "00000000" {
			if found || failed == "" || f[3] != "0003" || f[6] != "5" || routeAddr(f[2]).String() != failed {
				return false
			}
			found = true
		}
	}
	if found != (failed != "") {
		return false
	}
	for _, route := range s.Route {
		gw, err := netip.ParseAddr(route.Nexthop)
		if route.Target == "0.0.0.0" && route.Mask != nil && *route.Mask == 0 && len(route.Table) == 0 && err == nil && gw.Is4() && gw.IsGlobalUnicast() {
			return !found || gw.String() == failed
		}
	}
	return false
}

func suspectGateway(routes, arp string) string {
	id := routeIdentity(routes, func(dev string) bool { return dev == "wan" })
	f := strings.Split(id, "/")
	if len(f) != 3 || f[2] != "5" {
		return ""
	}
	gw := routeAddr(f[1]).String()
	for line := range strings.Lines(arp) {
		a := strings.Fields(line)
		if len(a) == 6 && a[0] == gw && a[1] == "0x1" && a[2] == "0x0" && a[5] == "wan" {
			return gw
		}
	}
	return ""
}

func wanFault() string {
	const device = "/sys/class/net/wan/"
	if wiredText(device+"carrier") != "1" {
		return ""
	}
	routes := wiredText("/proc/net/route")
	failed := ""
	if wiredDefault(routes) {
		failed = suspectGateway(routes, wiredText("/proc/net/arp"))
		if failed == "" {
			return ""
		}
		// No ARP probes. An idle neighbour, cache miss or INCOMPLETE entry
		// is normal and never triggers a renewal.
		neigh, err := radioOutput("", "/sbin/ip", "-4", "neigh", "show", "to", failed, "dev", "wan")
		if err != nil || !strings.HasSuffix(strings.TrimSpace(string(neigh)), " FAILED") {
			return ""
		}
	}
	raw, err := radioOutput("", "/bin/ubus", "call", "network.interface.wan", "status")
	epoch := wiredText(device + "carrier_changes")
	if err != nil || epoch == "" || !badLease(raw, routes, failed) {
		return ""
	}
	return epoch + "/" + failed + "/" + revisionOf("/etc/config/network")
}

func healWAN(key string) bool {
	if !settingsIdle("network") || wanFault() != key || portalActive() {
		return false
	}
	// Renew only this lease. An acknowledged renew is asynchronous, so keep
	// the cooldown until the kernel confirms a route on a later tick.
	if command(5, "/bin/ubus", "call", "network.interface.wan", "renew") != nil {
		clockLog("user.warn", "WAN lease renewal failed; backing off")
	}
	return false
}

func missingGuard() string {
	raw, err := radioOutput("", "/usr/sbin/nft", "list", "tables")
	if err == nil && !strings.Contains("\n"+string(raw)+"\n", "\ntable inet axgate\n") {
		return revisionOf(runtimeConfig)
	}
	return ""
}

func healGuard(key string) bool {
	if !settingsIdle("firewall", "network") || !exists(runtimeConfig) || missingGuard() != key {
		return false
	}
	// ax-route verifies the current LAN rule and local route. Never replace
	// fw4 or restart the proxy in response to a missing capture table.
	if command(5, route, "up") != nil {
		clockLog("user.warn", "Could not restore proxy capture; check policy routing")
		return false
	}
	return true
}

func (h *localHealth) tick(now time.Time, proxyReady bool) {
	if bootSeconds() < 90 {
		return
	}
	if proxyReady {
		h.guard.tick(now, 5*time.Minute, missingGuard, healGuard)
	} else {
		h.guard = localCheck{}
	}
	if !dnsPending() {
		h.dns.tick(now, 3*time.Minute, dnsFault, healDNS)
	} else {
		h.dns = localCheck{}
	}
	if !portalActive() {
		h.wan.tick(now, 2*time.Minute, wanFault, healWAN)
	} else {
		h.wan = localCheck{}
	}
}
