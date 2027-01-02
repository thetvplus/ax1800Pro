package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"testing"
	"time"
)

// A single-question A responder for the private network namespace. Different
// answers identify the chosen upstream without using a real resolver.
func mediaDNS(t *testing.T, last byte) string {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 1024)
		for {
			n, peer, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 17 {
				continue
			}
			end := bytes.IndexByte(buf[12:n], 0) + 17
			if end < 17 || end > n {
				continue
			}
			buf[2], buf[3], buf[7], buf[11] = 0x81, 0x80, 1, 0
			pc.WriteTo(append(buf[:end], 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 2, 0, 4, 203, 0, 113, last), peer)
		}
	}()
	return pc.LocalAddr().String()
}

func TestMediaFallbackScope(t *testing.T) {
	p := sampleProfile(t)
	p.Enabled = true
	p.DNS.DirectHTTPS = true
	builtin := p
	builtin.Routes.Mode = "cn"
	for _, mode := range []string{"", "cn", "global", "custom", "imported"} {
		p.Routes = routes{Mode: mode, Custom: defaults, Imported: defaults}
		c := config(p)
		policy, _ := c["dns"].(node)["nameserver-policy"].(node)
		s, ok := c["sniffer"].(node)
		if mode != "" && mode != "cn" {
			if ok || len(policy) > 1 || sameForwarding(p, builtin) || sameForwarding(builtin, p) {
				t.Fatalf("changed user policy %q", mode)
			}
			continue
		}
		if !sameForwarding(p, builtin) || len(policy) != 1+len(downloadHosts) {
			t.Fatalf("missing download policy %q", mode)
		}
		for _, host := range downloadHosts {
			if !validName(host) || !reflect.DeepEqual(policy[host], policy["rule-set:CN-SITES"]) {
				t.Fatalf("unexpected download policy for %s", host)
			}
		}
		if !ok || s["enable"] != true || s["parse-pure-ip"] != true || s["force-dns-mapping"] != false ||
			s["override-destination"] != false || !reflect.DeepEqual(s["skip-dst-address"], []string{"rule-set:CN-IP"}) {
			t.Fatal(s)
		}
		ports := s["sniff"].(node)
		if len(ports) != 3 || !slices.Equal(c["rules"].([]string), []string{"RULE-SET,CN-SITES,DIRECT", "RULE-SET,CN-IP,DIRECT,no-resolve", "MATCH,AX-OUT"}) {
			t.Fatal("unexpected protocols or fallback")
		}
		for name, port := range map[string]string{"HTTP": "80", "TLS": "443", "QUIC": "443"} {
			if !reflect.DeepEqual(ports[name], node{"ports": []string{port}}) {
				t.Fatal(ports)
			}
		}
	}
	builtin.DNS.DirectHTTPS = false
	if len(config(builtin)["dns"].(node)["nameserver-policy"].(node)) != 1 {
		t.Fatal("extra download names must never be sent to plaintext DNS")
	}
}

// Exercise the pinned engine and MRS tables. The local tunnel carries only a
// destination IP, so the HTTP Host is the only way to recover the service.
func TestMihomoMediaSplit(t *testing.T) {
	bin := os.Getenv("TEST_MIHOMO")
	if bin == "" {
		t.Skip("set TEST_MIHOMO")
	}
	dir := t.TempDir()
	p := sampleProfile(t)
	if err := prepare(dir, os.Getenv("TEST_ASSETS"), p); err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Host", r.Host)
		w.WriteHeader(http.StatusNoContent)
	}))
	shared := os.Getenv("TEST_CDN_NS") == "1"
	if shared {
		if ifaces, err := net.Interfaces(); err != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" {
			t.Fatal("shared CDN fixture requires isolated loopback")
		}
		origin.Listener.Close()
		ln, err := net.Listen("tcp4", "203.0.113.2:0")
		if err != nil {
			t.Fatal(err)
		}
		origin.Listener = ln
	}
	origin.Start()
	defer origin.Close()
	target := origin.Listener.Addr().String()
	_, port, err := net.SplitHostPort(target)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	var dnsAddr string
	dns := node{}
	if shared {
		p.DNS.DirectHTTPS = true
		dnsAddr = "127.0.0.1:1053"
		dns = node{"enable": true, "listen": dnsAddr, "enhanced-mode": "redir-host",
			"nameserver": []string{mediaDNS(t, 3)}, "proxy-server-nameserver": []string{mediaDNS(t, 2)}}
	}
	c := node{"dns": dns}
	configureRules(c, p)
	if !shared {
		delete(c, "dns")
	}
	c["sniffer"].(node)["sniff"].(node)["HTTP"] = node{"ports": []string{port}}
	c["tunnels"] = []node{{"network": []string{"tcp"}, "address": addr, "target": target}}
	// Never contact a real upstream, even when a rule is missing.
	c["proxy-groups"] = []node{{"name": "AX-OUT", "type": "select", "proxies": []string{"REJECT"}}}
	c["external-controller-unix"] = "control.sock"
	ln.Close()
	if err := save(dir+"/config.yaml", marshal(c)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-d", dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	api := localAPI(dir + "/control.sock")
	defer api.client.CloseIdleConnections()
	if !waitFor(func() bool { return api.call("GET", "/version", nil, &node{}) }, 5*time.Second) {
		t.Fatal("controller unavailable")
	}
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 2 * time.Second}
	dial := func(host string) (bool, error) {
		req, err := http.NewRequest(http.MethodGet, "http://"+addr, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := client.Do(req)
		direct := err == nil && resp.StatusCode == http.StatusNoContent && resp.Header.Get("X-Host") == host
		if resp != nil {
			resp.Body.Close()
		}
		return direct, err
	}
	// The controller can answer before providers and tunnel listeners are
	// ready. Confirm the full request path before checking negative cases.
	if !waitFor(func() bool { ok, _ := dial("pan.quark.cn"); return ok }, 5*time.Second) {
		t.Fatal("media tunnel unavailable")
	}
	check := func(host string, want bool) {
		t.Helper()
		direct, err := dial(host)
		if direct != want {
			t.Errorf("%s direct=%t, want %t, err=%v", host, direct, want, err)
		}
	}
	for _, host := range []string{
		"pan.quark.cn", "drive-pc.quark.cn", "drive.quark.cn", "file.uc.cn", "cdn.baidupcs.com",
		"upos.bilivideo.com", "cdn.bilivideo.cn", "video.tc.qq.com", "video.qiyi.com",
		"cdn.youku.com", "v.douyinvod.com", "cdn.mgtv.com", "cdn.kwaicdn.com",
	} {
		check(host, true)
	}
	for _, host := range []string{"quark.cn.example.org", "notbilivideo.com", "www.google.com", "example.invalid"} {
		check(host, false)
	}
	if shared {
		resolve := func(name, ip string) {
			t.Helper()
			ips, err := lookupAt(name, dnsAddr, 2*time.Second)
			if err != nil || len(ips) != 1 || ips[0].String() != ip {
				t.Fatalf("%s got %v, want %s, err=%v", name, ips, ip, err)
			}
		}
		for _, name := range []string{"accounts.google.com", "x.dl.google.com", "dl.google.com.example.org", "appleid.apple.com"} {
			resolve(name, "203.0.113.3")
		}
		// A unique answer is usable until its TTL expires.
		resolve("pan.quark.cn", "203.0.113.2")
		check("pan.quark.cn", true)
		time.Sleep(2100 * time.Millisecond)
		check("example.org", false)
		// Shared CDN edges must use the request host, never the last DNS answer.
		resolve("pan.quark.cn", "203.0.113.2")
		for _, name := range downloadHosts {
			resolve(name, "203.0.113.2")
		}
		check("pan.quark.cn", true)
		check("dl.google.com", false)
		resolve("upos.bilivideo.com", "203.0.113.2")
		check("upos.bilivideo.com", true)
		check("example.org", false)
	}
}
