package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
)

func sampleProfile(t *testing.T) profile {
	t.Helper()
	p, _, err := parseProfile([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRejectBrokenState(t *testing.T) {
	for _, tt := range []struct {
		name   string
		damage func(*profile)
	}{
		{"short geosite", func(p *profile) { p.Routes = routes{Mode: "custom", Custom: []string{"GEOSITE", "MATCH,DIRECT"}} }},
		{"invalid target", func(p *profile) { p.Routes = routes{Mode: "imported", Imported: []string{"MATCH,Unknown"}} }},
		{"unsupported mode", func(p *profile) { p.Routes.Mode = "typo" }},
		{"missing node name", func(p *profile) { delete(p.Nodes[0], "name") }},
		{"unsupported parameter", func(p *profile) { p.Nodes[0]["interface-name"] = "foo" }},
		{"bad port", func(p *profile) { p.Nodes[0]["port"] = 0 }},
		{"duplicate node", func(p *profile) { p.Nodes[1]["name"] = p.Nodes[0]["name"] }},
		{"wrong selected", func(p *profile) { p.Plan = single(1) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := sampleProfile(t)
			tt.damage(&p)
			path := t.TempDir() + "/current.json"
			if err := save(path, marshal(p)); err != nil {
				t.Fatal(err)
			}
			if _, err := load(path); err == nil {
				t.Fatal("accepted damaged state")
			}
		})
	}
}

func TestRefuseUnencodableProfile(t *testing.T) {
	p := sampleProfile(t)
	dir := t.TempDir()
	path := dir + "/current.json"
	if err := save(path, marshal(p)); err != nil {
		t.Fatal(err)
	}
	next := sampleProfile(t)
	next.Nodes[1]["up"] = math.NaN()
	if err := update(p, next, dir, func(profile, profile) error { return nil }); err == nil {
		t.Error("accepted an unserializable unused node")
	}
	if _, err := load(path); err != nil {
		t.Error("previously valid file destroyed")
	}
	bad := []byte("proxies:\n  - {name: invalid, type: socks5, server: example.org, port: 44, up: .inf}")
	if _, _, err := parseProfile(bad); err == nil {
		t.Error("non-finite YAML number accepted")
	}
}

func TestWriteFailureDoesNotRestart(t *testing.T) {
	p := sampleProfile(t)
	p.Enabled = true
	next := p
	next.Routes.Mode = "global"
	var changes int
	apply := func(profile, profile) error { changes++; return nil }
	if err := update(p, next, t.TempDir()+"/not-mounted", apply); err == nil || changes != 0 {
		t.Fatalf("changed a working service %d times before detecting storage failure", changes)
	}
}
func TestNoRestartForUnusedNodes(t *testing.T) {
	p := sampleProfile(t)
	p.Enabled = true
	next := sampleProfile(t)
	next.Enabled = true
	next.Nodes[1]["name"] = "unused"
	calls := 0
	dir := t.TempDir()
	if err := update(p, next, dir, func(profile, profile) error { calls++; return nil }); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("unused node update restarted proxy %d times", calls)
	}
	if restored, e := load(dir + "/current.json"); e != nil || restored.Nodes[1]["name"] != "unused" {
		t.Fatal("not saved")
	}
}
func TestFailedApplyKeepsHistory(t *testing.T) {
	dir := t.TempDir()
	p := sampleProfile(t)
	p.Enabled = true
	prev := sampleProfile(t)
	if save(dir+"/previous.json", marshal(prev)) != nil || save(dir+"/current.json", marshal(p)) != nil {
		t.Fatal("setup")
	}
	next := p
	next.Routes.Mode = "global"
	calls := 0
	if update(p, next, dir, func(_, to profile) error {
		calls++
		if to.Routes.Mode == "global" {
			return errors.New("unavailable")
		}
		return nil
	}) == nil || calls != 2 {
		t.Fatal("rollback missing")
	}
	for _, file := range []string{"/current.json", "/previous.json"} {
		x, err := load(dir + file)
		if err != nil || x.Enabled != (file == "/current.json") {
			t.Fatal("history changed on error")
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatal("stale temporary files")
	}
}
func TestDriveRejectsOvermount(t *testing.T) {
	base := "99 22 179:24 / /mnt/axdata rw,nodev,noexec,nosuid,relatime - ext4 /dev/mmcblk0p24 rw"
	for _, other := range []string{
		"100 99 0:23 / /mnt/axdata rw - tmpfs tmpfs rw",
		"100 99 0:23 / /mnt/axdata/AX-Cloud/share rw - tmpfs tmpfs rw",
	} {
		if dataDevice(base+"\n"+other) != "" {
			t.Error("accepted an overlaid or nested filesystem")
		}
	}
}

func TestHostsTruncation(t *testing.T) {
	dir := t.TempDir()
	src := "ads.example.org\nnews.example.org\n"
	reloads := 0
	reload := func() error { reloads++; return nil }
	if _, err := changeHosts(dir, "replace", strings.NewReader(src), reload); err != nil {
		t.Fatal(err)
	}
	f := hostStatus(dir).Path
	st, _ := os.Stat(f)
	if err := os.Truncate(f, st.Size()-3); err != nil {
		t.Fatal(err)
	}
	if _, err := changeHosts(dir, "merge", strings.NewReader("next.example.org"), reload); err == nil || reloads != 1 {
		t.Error("silently merged damaged rules")
	}
	st2, err := changeHosts(dir, "replace", strings.NewReader(src), reload)
	if err != nil || st2.Unchanged || reloads != 2 {
		t.Fatal("replacement did not repair the table", st2, err)
	}
	b, _ := os.ReadFile(f)
	if !strings.HasSuffix(string(b), "0.0.0.0 news.example.org\n") {
		t.Fatal("same checksum header concealed truncation")
	}
}

func BenchmarkHostMerge(b *testing.B) {
	for _, n := range []int{250000, 500000, 800000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var lines strings.Builder
			for i := 0; i < n; i++ {
				fmt.Fprintf(&lines, "0.0.0.0 ads%06d.example.org\n", i)
			}
			data := lines.String()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, s, err := domains(strings.NewReader(data), strings.NewReader(data), n)
				if err != nil || s.Duplicates != n {
					b.Fatal(err)
				}
			}
		})
	}
}
