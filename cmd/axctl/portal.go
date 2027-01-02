package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// Leases live only in RAM. The short kernel lease must never outlive
// the absolute, monotonic 10-minute deadline, even when axclock restarts.
const wifiLease = 40

var staDevice = regexp.MustCompile(`^phy[01]-sta[0-9]{1,2}$`)
var wifiChanged = errors.New("无线外网已变化或隔离未就绪，请刷新后再试")

type wifiGrant struct {
	Link, Path, Peer, MAC string
}

func wifiIdentity(path, status, boot string) (string, int) {
	parts := strings.Split(path, "/")
	fields := strings.Fields(status)
	if len(parts) != 5 || !staDevice.MatchString(parts[0]) || boot == "" ||
		len(fields) < 3 || fields[0] != "Connected" || fields[1] != "to" {
		return "", 0
	}
	idx, e := strconv.Atoi(parts[3])
	if e != nil || idx < 1 {
		return "", 0
	}
	if _, err := strconv.ParseUint(parts[4], 10, 64); err != nil {
		return "", 0
	}
	mac, e := net.ParseMAC(fields[2])
	if e != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return "", 0
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(boot+" "+path+" "+mac.String()))), idx
}

func wifiLink(path string) (string, int) {
	dev, _, _ := strings.Cut(path, "/")
	if !staDevice.MatchString(dev) {
		return "", 0
	}
	raw, e := radioOutput("", "/usr/sbin/iw", "dev", dev, "link")
	if e != nil {
		return "", 0
	}
	return wifiIdentity(path, string(raw), wiredText("/proc/sys/kernel/random/boot_id"))
}

func wifiView() node {
	s, now := wiredStateNow(), bootSeconds()
	if s.WiFi != nil && s.LoginUntil > now {
		return node{"seconds": s.LoginUntil - now}
	}
	if s.Link != "" || s.LoginUntil > now || s.Since == 0 {
		return nil
	}
	path := currentRoute()
	if dev, _, _ := strings.Cut(path, "/"); !staDevice.MatchString(dev) {
		return nil
	}
	token, _ := wifiLink(probeUplink(wiredText))
	if token == "" {
		return nil
	}
	return node{"token": token}
}

func wifiRules(addr netip.Addr, mac string, idx int, dnsIP netip.Addr, remaining int64) string {
	lease := min(remaining, wifiLease)
	return fmt.Sprintf("add element inet axwired wifi_login { %s . %s timeout %ds }\n"+
		"add element inet axwired wifi_dev { %d timeout %ds }\n"+
		"add rule inet axwired wifi_dns ct mark set 0x18a1 dnat ip to %s\n", addr, mac, lease, idx, lease, dnsIP)
}

func beginWiFi(s wiredState, now int64, token, peer string) error {
	if token == "" {
		return wifiChanged
	}
	s.WiFi = &wifiGrant{Link: token, Path: probeUplink(wiredText), Peer: peer}
	s.Next = 0
	s.LoginUntil = now + loginLease
	return renewWiFi(s)
}

func renewWiFi(s wiredState) error {
	g := s.WiFi
	addr, mac, lan, err := portalPeer(g.Peer)
	if err != nil {
		return err
	}
	token, idx := wifiLink(g.Path)
	if token == "" || token != g.Link || g.MAC != "" && g.MAC != mac {
		return wifiChanged
	}
	g.MAC = mac
	dev, _, _ := strings.Cut(g.Path, "/")
	// Require the active project rule. Never add broad fw4 accepts or
	// remove the normal isolation rule to work around a custom firewall.
	rules, err := radioOutput("", "/usr/sbin/nft", "list", "chain", "inet", "fw4", "forward_lan")
	if err != nil || !managedWiFiRule(string(rules)) {
		return wifiChanged
	}
	raw, _ := radioOutput("", "/bin/ubus", "call", "network.interface.wwan", "status")
	resolver := resolverOn(raw, lan, dev)
	if !resolver.IsValid() {
		return errors.New("无线外网未提供可用的 DNS，请检查上游网络")
	}
	now := bootSeconds()
	if now == 0 || now >= s.LoginUntil || s.Next != 0 && now >= s.Next+wifiLease/2 || probeUplink(wiredText) != g.Path || currentWire().Token != "" {
		return wifiChanged
	}
	s.Next = now + wifiLease/2
	return installWired(s, wifiRules(addr, mac, idx, resolver, s.LoginUntil-now))
}

func managedWiFiRule(rules string) bool {
	for line := range strings.Lines(rules) {
		if strings.Contains(line, "!fw4: AX-WWAN-private") && strings.Contains(line, "jump reject_to_axpublic") &&
			(strings.Contains(line, "mark != 0x000018a1 ") || strings.Contains(line, "mark != 0x18a1 ")) {
			return true
		}
	}
	return false
}

func maintainWiFi(s, strict wiredState, now int64) error {
	if probeUplink(wiredText) == s.WiFi.Path {
		if now < s.Next {
			return nil
		}
		// Never revive an expired grant after a long scheduler outage.
		if now < s.Next+wifiLease/2 && renewWiFi(s) == nil {
			return nil
		}
	}
	return installWired(strict, "")
}
