package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	wiredHome  = data + "/wired-home"
	wiredRAM   = run + "/wired.json"
	wiredRules = assets + "/wired.nft"
	homeLease  = 120
	loginLease = 600
)

var (
	wiredErr = errors.New("有线防护未能应用，请检查防火墙")
	linkErr  = errors.New("有线上游已变化或尚未确认，请稍后刷新状态")
)

// Profile excludes the DHCP lease. Token also identifies this particular
// cable insertion, so an old admin tab cannot authorize the next network.
type wiredLink struct{ Profile, Token, Gateway string }

// Kernel tables can contain many unrelated peers. Keep only the columns
// needed by the caller and report overflow for exact-length checks.
func tableFields(row string, dst []string) int {
	n := 0
	for value := range strings.FieldsSeq(row) {
		if n == len(dst) {
			return n + 1
		}
		dst[n] = value
		n++
	}
	return n
}

func routeAddr(s string) netip.Addr {
	n, err := strconv.ParseUint(s, 16, 32)
	if err != nil || len(s) != 8 {
		return netip.Addr{}
	}
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], uint32(n))
	return netip.AddrFrom4(b)
}

func arpMAC(table, device, ip string) string {
	var f [6]string
	for row := range strings.SplitSeq(table, "\n") {
		if !strings.Contains(row, ip) || tableFields(row, f[:]) != len(f) || f[0] != ip || f[5] != device || f[1] != "0x1" || f[2] != "0x2" {
			continue
		}
		mac, err := net.ParseMAC(f[3])
		if err == nil && len(mac) == 6 && mac[0]&1 == 0 && mac.String() != "00:00:00:00:00:00" {
			return mac.String()
		}
	}
	return ""
}

// A default route can keep the uplink active without proving identity.
// Duplicate or malformed gateways must never authorize the home network.
type wanRoute struct {
	table   string
	gateway netip.Addr
	present bool
}

func inspectWAN(routes string) wanRoute {
	r := wanRoute{table: routes}
	var f [8]string
	seen := false
	for row := range strings.SplitSeq(routes, "\n") {
		if !strings.Contains(row, "wan") || tableFields(row, f[:]) < 8 || f[0] != "wan" || f[1] != "00000000" || f[3] != "0003" || f[7] != "00000000" {
			continue
		}
		r.present = r.present || f[2] != "00000000"
		if seen {
			r.gateway = netip.Addr{}
			if r.present {
				break
			}
			continue
		}
		seen = true
		if gw := routeAddr(f[2]); gw.Is4() && gw.IsGlobalUnicast() && !gw.IsLoopback() {
			r.gateway = gw
		}
	}
	return r
}

func (r wanRoute) identify(arp, generation string) wiredLink {
	gw := r.gateway
	if !gw.IsValid() || generation == "" {
		return wiredLink{}
	}
	var subnet netip.Prefix
	var f [8]string
	for row := range strings.SplitSeq(r.table, "\n") {
		if !strings.Contains(row, "wan") || tableFields(row, f[:]) < 8 || f[0] != "wan" || f[2] != "00000000" || f[3] != "0001" {
			continue
		}
		ones, bits := net.IPMask(routeAddr(f[7]).AsSlice()).Size()
		prefix := netip.PrefixFrom(routeAddr(f[1]), ones)
		if bits == 32 && ones > 0 && prefix.Contains(gw) && ones > subnet.Bits() {
			subnet = prefix.Masked()
		}
	}
	address := gw.String()
	mac := arpMAC(arp, "wan", address)
	if !subnet.IsValid() || mac == "" {
		return wiredLink{}
	}
	profileSum := sha256.Sum256([]byte(address + " " + subnet.String() + " " + mac))
	profile := hex.EncodeToString(profileSum[:])
	tokenSum := sha256.Sum256([]byte(profile + " " + generation))
	return wiredLink{profile, hex.EncodeToString(tokenSum[:]), address}
}

func wiredText(path string) string {
	if strings.HasPrefix(path, "/sys/class/net/") || path == "/proc/sys/kernel/random/boot_id" {
		value, _ := linkValue(path)
		return value
	}
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

// These synchronous Linux attributes are tiny but report page-sized files.
// Read through EOF without registering each attribute with the Go poller.
func linkValue(path string) (string, bool) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", false
	}
	defer syscall.Close(fd)
	var buf [128]byte
	for n := 0; n < len(buf); {
		k, err := syscall.Read(fd, buf[n:])
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return "", false
		}
		if k == 0 {
			value := strings.TrimSpace(string(buf[:n]))
			return value, value != ""
		}
		n += k
	}
	return "", false
}

type wireSample struct {
	link         wiredLink
	wired, known bool
}

// Only the boot ID is immutable for the lifetime of this process. If procfs
// was not ready on first use, continue reading it on subsequent checks.
var initialBootID = sync.OnceValue(func() string { return wiredText("/proc/sys/kernel/random/boot_id") })

func sampleWire() wireSample {
	const dev = "/sys/class/net/wan/"
	b, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return wireSample{}
	}
	route := inspectWAN(string(b))
	if !route.present {
		return wireSample{known: true}
	}
	carrier, ok := linkValue(dev + "carrier")
	s := wireSample{wired: carrier == "1", known: ok}
	if !s.wired || !route.gateway.IsValid() {
		return s
	}
	boot := initialBootID()
	if boot == "" {
		boot = wiredText("/proc/sys/kernel/random/boot_id")
	}
	idx, count := wiredText(dev+"ifindex"), wiredText(dev+"carrier_changes")
	if boot != "" && idx != "" && count != "" {
		s.link = route.identify(wiredText("/proc/net/arp"), boot+" "+idx+" "+count)
	}
	return s
}

func currentWire() wiredLink { return sampleWire().link }

func reachableGateway(link wiredLink) bool {
	// A STALE neighbour from a previous lease cannot establish new trust.
	out, err := radioOutput("", "/sbin/ip", "-4", "neigh", "show", "to", link.Gateway, "dev", "wan")
	return err == nil && strings.HasSuffix(strings.TrimSpace(string(out)), " REACHABLE") && currentWire() == link
}

type wiredState struct {
	Link                                      string
	Since, HomeUntil, LoginUntil, Next, Retry int64
	WiFi                                      *wifiGrant `json:",omitempty"`
}

func bootSeconds() int64 {
	var info syscall.Sysinfo_t
	if syscall.Sysinfo(&info) != nil {
		return 0
	}
	return info.Uptime
}

func wiredStateNow() wiredState {
	var s wiredState
	b, err := os.ReadFile(wiredRAM)
	if err != nil || json.Unmarshal(b, &s) != nil {
		return wiredState{}
	}
	return s
}

func (s wiredState) stable(link wiredLink, now int64) bool {
	return s.Since > 0 && now >= s.Since+3 && link.Token != "" && s.Link == link.Token
}

func wiredView() node {
	s, now, link := wiredStateNow(), bootSeconds(), currentWire()
	home := wiredText(wiredHome)
	v := node{"saved": exists(wiredHome), "mode": "isolated"}
	switch {
	case s.Since == 0 || now == 0:
		v["mode"] = "error"
	case !s.stable(link, now):
		v["mode"] = "waiting"
	case s.HomeUntil > now && home == link.Profile:
		v["mode"] = "home"
	case s.LoginUntil > now && s.WiFi == nil:
		v["mode"] = "login"
		v["seconds"] = s.LoginUntil - now
	default:
		v["token"] = link.Token
	}
	return v
}

func portalResolver(raw []byte, lan netip.Prefix) netip.Addr {
	return resolverOn(raw, lan, "wan")
}

func resolverOn(raw []byte, lan netip.Prefix, device string) netip.Addr {
	var w struct {
		Up     bool
		Device string   `json:"l3_device"`
		DNS    []string `json:"dns-server"`
	}
	if !lan.IsValid() || json.Unmarshal(raw, &w) != nil || !w.Up || w.Device != device {
		return netip.Addr{}
	}
	for _, ip := range w.DNS {
		addr, err := netip.ParseAddr(ip)
		if err == nil && addr.Is4() && addr.IsGlobalUnicast() && !addr.IsLoopback() && !lan.Contains(addr) {
			return addr
		}
	}
	return netip.Addr{}
}

func portalRules(peer string) (string, error) {
	addr, mac, lan, err := portalPeer(peer)
	if err != nil {
		return "", err
	}
	raw, _ := radioOutput("", "/bin/ubus", "call", "network.interface.wan", "status")
	resolver := portalResolver(raw, lan)
	if !resolver.IsValid() {
		return "", errors.New("未取得有线网络的可用 DNS，请检查 DHCP 后重试")
	}
	return fmt.Sprintf("add element inet axwired login { %s . %s timeout %ds }\nadd rule inet axwired portal_dns ct mark set 0x18a0 dnat ip to %s\n", addr, mac, loginLease, resolver), nil
}

func portalPeer(peer string) (netip.Addr, string, netip.Prefix, error) {
	addr, err := netip.ParseAddr(peer)
	addr = addr.Unmap()
	mac := arpMAC(wiredText("/proc/net/arp"), "br-lan", addr.String())
	var lan netip.Prefix
	if err != nil || !addr.Is4() || !addr.IsPrivate() || mac == "" {
		return addr, "", lan, errors.New("请从直连本机的设备通过局域网 IPv4 地址打开后台")
	}
	iface, err := net.InterfaceByName("br-lan")
	if err != nil {
		return addr, "", lan, linkErr
	}
	addrs, _ := iface.Addrs()
	for _, a := range addrs {
		if p, e := netip.ParsePrefix(a.String()); e == nil && p.Contains(addr) {
			return addr, mac, p, nil
		}
	}
	return addr, "", lan, linkErr
}

func wiredBatch(rules string) bool {
	_, err := radioOutput(rules, "/usr/sbin/nft", "-f", "-")
	return err == nil
}

// One nft transaction per switch. Kernel timeouts survive a stalled clock
// process and do not depend on NTP, LuCI or a browser staying open.
func installWired(s wiredState, extra string) error {
	base, err := os.ReadFile(wiredRules)
	if err != nil || !wiredBatch(string(base)+"\n"+extra) {
		_ = os.Remove(wiredRAM)
		return wiredErr
	}
	if err = saveJSON(wiredRAM, s); err != nil {
		_ = os.Remove(wiredRAM)
		if extra != "" {
			wiredBatch(string(base))
		}
	}
	return err
}

func syncWired(op, token, peer string) error {
	var sample wireSample
	return sample.sync(op, token, peer)
}

func (sample *wireSample) sync(op, token, peer string) error {
	lock, err := tryLock(run + "/wired.lock")
	if op == "wired-reset" || op == "wifi-reset" {
		for i := 0; errors.Is(err, busyErr) && i < 20; i++ {
			time.Sleep(25 * time.Millisecond)
			lock, err = tryLock(run + "/wired.lock")
		}
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	*sample = sampleWire()
	now, link, s := bootSeconds(), sample.link, wiredStateNow()
	strict := wiredState{Link: link.Token, Since: now, Next: now + homeLease}
	if op == "wifi-end" || op == "wifi-reset" {
		if s.WiFi == nil {
			return nil
		}
		return installWired(strict, "")
	}
	if op == "wifi-login" {
		if now == 0 || s.Since == 0 || link.Token != "" || s.Link != "" || s.LoginUntil > now {
			return wifiChanged
		}
		return beginWiFi(strict, now, token, peer)
	}
	if op == "wired-reset" || op == "wired-forget" || op == "wired-end" || now == 0 || s.Since == 0 || s.Link != link.Token {
		if err = installWired(strict, ""); err != nil {
			return err
		}
		if op == "wired-forget" {
			return removeSetting(wiredHome)
		}
		if op == "wired-login" || op == "wired-home" {
			return linkErr
		}
		return nil
	}
	if op == "wired-home" || op == "wired-login" {
		if token != link.Token || !s.stable(link, now) || s.HomeUntil > now || s.LoginUntil > now {
			return linkErr
		}
		if op == "wired-login" {
			rules, e := portalRules(peer)
			if e != nil {
				return e
			}
			if currentWire() != link {
				return linkErr
			}
			s.LoginUntil = now + loginLease
			return installWired(s, rules)
		}
		if exists(wiredHome) || !reachableGateway(link) {
			return linkErr
		}
		if err = save(wiredHome, []byte(link.Profile+"\n")); err != nil {
			return err
		}
	}
	if s.LoginUntil > now {
		if s.WiFi != nil {
			return maintainWiFi(s, strict, now)
		}
		return nil
	}
	if s.LoginUntil != 0 {
		return installWired(strict, "")
	}
	if !s.stable(link, now) || wiredText(wiredHome) != link.Profile {
		if s.HomeUntil != 0 {
			return installWired(strict, "")
		}
		if now >= s.Next {
			if _, e := radioOutput("", "/usr/sbin/nft", "list", "chain", "inet", "axwired", "transit"); e != nil {
				return installWired(strict, "")
			}
			s.Next = now + homeLease
			return saveJSON(wiredRAM, s)
		}
		return nil
	}
	if s.HomeUntil > now+homeLease/2 {
		return nil
	}
	if s.HomeUntil <= now && op != "wired-home" {
		if now < s.Retry {
			return nil
		}
		if !reachableGateway(link) {
			s.Retry = now + 10
			return saveJSON(wiredRAM, s)
		}
	}
	if currentWire() != link {
		return linkErr
	}
	add := fmt.Sprintf("add element inet axwired home { \"wan\" timeout %ds }\n", homeLease)
	renewing := s.HomeUntil > now
	s.HomeUntil = now + homeLease
	if renewing && wiredBatch("flush set inet axwired home\n"+add) {
		return saveJSON(wiredRAM, s)
	}
	return installWired(s, add)
}
