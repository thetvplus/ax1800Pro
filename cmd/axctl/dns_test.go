package main

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"testing"
)

func TestDNSSplit(t *testing.T) {
	p := sampleProfile(t)
	p.Enabled = true
	p.Routes.Mode = "cn"
	if p.DNS != (dnsPlan{}) {
		t.Fatal("unexpected defaults")
	}
	d, e := parseDNS(`{"Direct":"223.5.5.5, 119.29.29.29","Proxy":"1.1.1.1 8.8.8.8","DirectHTTPS":false}`)
	if e != nil || d != p.DNS {
		t.Fatal("default DNS should not force a restart", e)
	}
	for _, raw := range []string{"", "{}", "null", `{"Proxy":"1.1.1.1"}`, `{"Direct":null,"Proxy":"","DirectHTTPS":true}`} {
		if _, e := parseDNS(raw); e == nil {
			t.Fatal("accepted incomplete DNS plan")
		}
	}
	for _, bad := range []string{"127.0.0.1", "192.168.33.1", "::1", "198.18.0.1", "169.254.0.1", "0.0.0.0", "8.8.8.8#DIRECT", "8.8.8.8:53", "dns.example.org", "1.1.1.1 1.1.1.1", "1.1.1.1 8.8.8.8 9.9.9.9"} {
		for _, plan := range []dnsPlan{{Direct: bad}, {Proxy: bad}} {
			if _, e := parseDNS(string(marshal(plan))); e == nil || plan.valid() {
				t.Fatal("accepted invalid DNS", bad)
			}
		}
	}
	next := p
	next.DNS, e = parseDNS(`{"Direct":" 223.5.5.5 ,223.6.6.6 ","Proxy":"9.9.9.9","DirectHTTPS":true}`)
	if e != nil || !next.valid() || sameForwarding(p, next) {
		t.Fatal("ignored DNS change", e)
	}
	if next.DNS.Direct != "" {
		t.Fatal("default encrypted endpoints")
	}
	x := config(next)["dns"].(node)
	want := []string{"https://223.5.5.5/dns-query", "https://223.6.6.6/dns-query"}
	for _, k := range []string{"default-nameserver", "proxy-server-nameserver"} {
		if !slices.Equal(x[k].([]string), want) {
			t.Fatal(k)
		}
	}
	if !slices.Equal(x["nameserver-policy"].(node)["rule-set:CN-SITES"].([]string), want) || !slices.Equal(x["nameserver"].([]string), []string{"https://9.9.9.9/dns-query#AX-OUT"}) {
		t.Fatal("wrong policy")
	}
	updated, _, e := importProfile(next, []byte(example))
	if e != nil || updated.DNS != next.DNS {
		t.Fatal("subscription changed DNS", e)
	}
	if bin := os.Getenv("TEST_MIHOMO"); bin != "" {
		dir := t.TempDir()
		if e := prepare(dir, os.Getenv("TEST_ASSETS"), next); e != nil {
			t.Fatal(e)
		}
		if out, e := exec.Command(bin, "-d", dir, "-t").CombinedOutput(); e != nil {
			t.Fatal(e, string(out))
		}
	}
	p.Enabled, next.Enabled = false, false
	if !sameRuntime(p, next) {
		t.Fatal("offline change would start proxy")
	}
}

func TestDNSRollback(t *testing.T) {
	dir := t.TempDir()
	old := sampleProfile(t)
	old.Enabled = true
	if err := saveJSON(dir+"/current.json", old); err != nil {
		t.Fatal(err)
	}
	next := old
	next.DNS.DirectHTTPS = true
	tried, restored := false, false
	failure := errors.New("resolver check failed")
	err := update(old, next, dir, func(from, to profile) error {
		if to.DNS.DirectHTTPS {
			tried = true
			return failure
		}
		restored = tried && from.DNS.DirectHTTPS
		return nil
	})
	saved, readErr := load(dir + "/current.json")
	if !errors.Is(err, failure) || !restored || readErr != nil || !sameProfile(old, saved) {
		t.Fatal("failed resolver change did not restore the live and saved configuration", err, readErr)
	}
}
