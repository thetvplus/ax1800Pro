package main

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"
)

// Only literal addresses can bootstrap a proxy before DNS is available.
// Keep the DoH path, TLS checks and outbound group under firmware control.
type dnsPlan struct {
	Direct      string
	Proxy       string
	DirectHTTPS bool
}

const defaultDirect = "223.5.5.5 119.29.29.29"
const defaultDirectHTTPS = "223.5.5.5 223.6.6.6"
const defaultProxy = "1.1.1.1 8.8.8.8"

func (d dnsPlan) directDefault() string {
	if d.DirectHTTPS {
		return defaultDirectHTTPS
	}
	return defaultDirect
}

func dnsIPs(s string) (string, error) {
	fields := strings.Fields(strings.ReplaceAll(s, ",", " "))
	if len(fields) > 2 {
		return "", errors.New("每组最多填写两个公网 IPv4 地址")
	}
	for i, field := range fields {
		ip, err := netip.ParseAddr(field)
		if err != nil || !ip.Is4() || !publicIP(ip) {
			return "", errors.New("请填写公网 IPv4 地址，多个地址用空格分隔")
		}
		if i > 0 && field == fields[0] {
			return "", errors.New("同一组 DNS 地址不能重复")
		}
	}
	return strings.Join(fields, " "), nil
}

func parseDNS(raw string) (dnsPlan, error) {
	var d dnsPlan
	var v struct {
		Direct, Proxy *string
		DirectHTTPS   *bool
	}
	if len(raw) > 512 || json.Unmarshal([]byte(raw), &v) != nil || v.Direct == nil || v.Proxy == nil || v.DirectHTTPS == nil {
		return d, errors.New("DNS 设置不完整，请重新填写")
	}
	direct, e := dnsIPs(*v.Direct)
	if e != nil {
		return d, e
	}
	proxy, e := dnsIPs(*v.Proxy)
	if e != nil {
		return d, e
	}
	d.DirectHTTPS = *v.DirectHTTPS
	if direct == d.directDefault() {
		direct = ""
	}
	if proxy == defaultProxy {
		proxy = ""
	}
	d.Direct, d.Proxy = direct, proxy
	return d, nil
}

func (d dnsPlan) valid() bool {
	for _, entry := range []string{d.Direct, d.Proxy} {
		if v, e := dnsIPs(entry); e != nil || v != entry {
			return false
		}
	}
	return true
}

func (d dnsPlan) resolvers() (direct, proxy []string) {
	if d.Direct == "" {
		d.Direct = d.directDefault()
	}
	if d.Proxy == "" {
		d.Proxy = defaultProxy
	}
	for _, ip := range strings.Fields(d.Direct) {
		if d.DirectHTTPS {
			ip = "https://" + ip + "/dns-query"
		}
		direct = append(direct, ip)
	}
	for _, ip := range strings.Fields(d.Proxy) {
		proxy = append(proxy, "https://"+ip+"/dns-query#AX-OUT")
	}
	return
}

// Only after an explicit live resolver change. Read from the new proxy
// listener, not dnsmasq's cache. The caller rolls back a failed candidate.
func verifyResolvers() error {
	for _, host := range []string{"www.qq.com", "cp.cloudflare.com"} {
		ips, err := lookupAt(host, "127.0.0.1:1053", 5*time.Second)
		if err == nil && len(ips) > 0 && !ips[0].IsUnspecified() && !ips[0].IsLoopback() {
			continue
		}
		return errors.New("新 DNS 未通过解析检查，请检查地址、网络和代理出口")
	}
	return nil
}
