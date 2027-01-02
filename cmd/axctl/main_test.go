package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Exercise raw input and arbitrary prior lines without a published table.
func domains(in, previous io.Reader, maxDomains int) ([]string, stats, error) {
	set := newDomains(maxDomains)
	if previous != nil {
		if err := set.read(previous, true); err != nil {
			return nil, set.stats, err
		}
	}
	return set.merge(in)
}

func TestHostsDedup(t *testing.T) {
	in := "\ufeff0.0.0.0 Ads.Example.org a.example.org # ad\r\n127.0.0.1 ADS.EXAMPLE.ORG.\n:: ads.example.org\nexample.test\n192.168.1.1 safe.org\n||ignore.org^\nbox.lan\nlocalhost\nlocal.local\n"
	names, s, e := domains(strings.NewReader(in), strings.NewReader("0.0.0.0 A.example.org\n"), 3)
	if e != nil || strings.Join(names, " ") != "a.example.org ads.example.org example.test" || s.Raw != 5 || s.Duplicates != 3 || s.Total != 3 || s.Added != 2 {
		t.Fatal(names, s, e)
	}
	if _, _, e = domains(strings.NewReader(in), nil, 2); e == nil {
		t.Fatal("over limit")
	}
	if _, _, e = domains(strings.NewReader("bad\n"), strings.NewReader("example.org\n"), 2); e == nil {
		t.Fatal("empty append")
	}
}
func TestHostsIndexGrowth(t *testing.T) {
	set := newDomains(48000)
	var want []string
	seen := map[string]bool{}
	for part := 0; part < 4; part++ {
		var input strings.Builder
		for j := 0; j < 20000; j++ {
			name := fmt.Sprintf("ads%05d.example.org", ((part*20000+j)*7919)%48000)
			fmt.Fprintln(&input, name)
			if !seen[name] {
				seen[name] = true
				want = append(want, name)
			}
		}
		if err := set.read(strings.NewReader(input.String()), false); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(want)
	if !slices.Equal(set.sorted(), want) || set.Duplicates != 80000-len(want) {
		t.Fatal("index differed from reference map", set.stats)
	}
}

func TestHostsLimits(t *testing.T) {
	for _, m := range []int{479, 981} {
		limit := forMemory(m).Hosts
		if (m == 479 && limit != 500000) || (m == 981 && limit != 800000) {
			t.Fatal("unexpected limit", m, limit)
		}
		var b strings.Builder
		for i := 0; i < limit; i++ {
			fmt.Fprintf(&b, "0.0.0.0 ads%d.example.org\n", i)
		}
		b.WriteString("127.0.0.1 AdS0.example.org.\n")
		_, s, e := domains(strings.NewReader(b.String()), nil, limit)
		if e != nil || s.Total != limit || s.Duplicates != 1 {
			t.Fatal(m, s, e)
		}
		b.WriteString("excess.example.org\n")
		if _, _, e = domains(strings.NewReader(b.String()), nil, limit); e == nil {
			t.Fatal("limit not enforced")
		}
	}
}
func changeHosts(dir, op string, in io.Reader, reload func() error) (stats, error) {
	if e := os.MkdirAll(dir+"/active", 0755); e != nil {
		return stats{}, e
	}
	if op == "hosts-on" || op == "hosts-off" {
		return stats{}, toggleHosts(dir, op == "hosts-on", reload)
	}
	names, st, e := readHosts(dir, op == "merge", in)
	if e != nil {
		return st, e
	}
	return feedPlan{}.installHosts(dir, hostStatus(dir), names, st, reload)
}

func TestHostTransactions(t *testing.T) {
	d := t.TempDir()
	calls := 0
	reload := func() error { calls++; return nil }
	s, e := changeHosts(d, "replace", strings.NewReader("a.example.org\nb.example.org\n"), reload)
	if e != nil || s.Total != 2 || calls != 1 {
		t.Fatal(s, e)
	}
	orig, _ := os.Stat(hostStatus(d).Path)
	s, e = changeHosts(d, "merge", strings.NewReader("A.EXAMPLE.ORG.\n"), reload)
	now, _ := os.Stat(hostStatus(d).Path)
	if e != nil || !s.Unchanged || calls != 1 || !os.SameFile(orig, now) {
		t.Fatal(s, e)
	}
	if _, e = changeHosts(d, "replace", strings.NewReader("c.example.org"), func() error { return errors.New("test failure") }); e == nil || hostStatus(d).Count != 2 {
		t.Fatal("failed restore")
	}
	if _, e = changeHosts(d, "hosts-off", nil, reload); e != nil || hostStatus(d).Enabled {
		t.Fatal("off")
	}
	if _, e = changeHosts(d, "merge", strings.NewReader("c.example.org"), reload); e != nil || !hostStatus(d).Enabled || hostStatus(d).Count != 3 {
		t.Fatal("merge", e)
	}
}

const example = `external-controller: 0.0.0.0:9000
secret: ignored
tun: {enable: true}
proxy-providers: {test: {type: http, url: "http://example.org"}}
rules: [MATCH,DIRECT]
proxies:
  - {name: one, type: socks5, server: 127.0.0.1, port: "1099", udp: true}
  - {name: two, type: http, server: example.org, port: 443, tls: true}
  - {name: two, type: ss, server: example.org, port: 99}
  - {name: direct, type: direct}
  - {name: odd, type: socks5, server: example.org, port: 0}
`

func TestSanitizedMihomo(t *testing.T) {
	p, skip, e := parseProfile([]byte(example))
	if e != nil || skip != 3 || len(p.Nodes) != 2 {
		t.Fatal(skip, e)
	}
	cfg := config(p)
	if cfg["log-level"] != "warning" {
		t.Fatal("unexpected proxy log threshold")
	}
	b := marshal(cfg)
	for _, forbidden := range []string{"external-controller", "secret", "tun", "proxy-providers", "MATCH,DIRECT", "example.org"} {
		if bytes.Contains(b, []byte(forbidden)) {
			t.Fatal(forbidden)
		}
	}
	if !bytes.Contains(b, []byte("MATCH,AX-OUT")) {
		t.Fatal("missing fixed rule")
	}
	if bin := os.Getenv("TEST_MIHOMO"); bin != "" {
		for i := range p.Nodes {
			p.Selected = i
			d := t.TempDir()
			if e = prepare(d, os.Getenv("TEST_ASSETS"), p); e != nil {
				t.Fatal(e)
			}
			if log, e := exec.Command(bin, "-d", d, "-t").CombinedOutput(); e != nil {
				t.Fatal(e, string(log))
			}
		}
	}
	for _, bad := range []string{"", "proxy-providers: {}", "proxies: [", "proxies: [{name: bad, type: socks5, server: test.local, port: 1, ws-opts: {private-key: 'oops'}}]"} {
		if _, _, e = parseProfile([]byte(bad)); e == nil {
			t.Fatal("unexpected success")
		}
	}
}
func TestNoOpAndRollback(t *testing.T) {
	p, _, _ := parseProfile([]byte(example))
	dir := t.TempDir()
	fail := func(from, to profile) error {
		if to.Enabled {
			return errors.New("start failed")
		}
		return nil
	}
	if e := update(profile{}, p, dir, fail); e != nil {
		t.Fatal(e)
	}
	before, _ := os.Stat(dir + "/current.json")
	for i := 0; i < 100; i++ {
		if update(p, p, dir, fail) != nil {
			t.Fatal(i)
		}
	}
	other := p
	other.Enabled = true
	if update(p, other, dir, fail) == nil {
		t.Fatal("should fail")
	}
	after, _ := os.Stat(dir + "/current.json")
	if !os.SameFile(before, after) {
		t.Fatal("no-op or failed change rewrote profile")
	}
	if after.Mode().Perm() != 0600 {
		t.Fatal("profile permissions")
	}
}
func TestHTTPSOnly(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "100.64.0.1", "192.168.0.1", "::1", "::ffff:169.254.169.254", "224.0.0.1", "0.0.0.0"} {
		if publicIP(netip.MustParseAddr(s)) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"file:///tmp/foo", "http://example.org", "https://a:b@example.org", "https://127.0.0.1/path"} {
		if _, e := fetch(s, "test"); e == nil {
			t.Fatal(s)
		}
	}
}

func marshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
