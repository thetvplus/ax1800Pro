package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestOverridesAndClear(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{dir, dir + "/hosts", dir}
	ok := func() error { return nil }
	old := "a.example.org\nb.example.org\n"
	if _, err := changeHosts(s.hosts, "replace", strings.NewReader(old), ok); err != nil {
		t.Fatal(err)
	}
	access := s.hosts + "/active/access"
	if err := os.WriteFile(access, []byte("192.168.2.1 device.lan\n"), 0644); err != nil {
		t.Fatal(err)
	}
	edit := func(text string) error {
		b, _ := json.Marshal(text)
		return s.saveCustom(strings.NewReader(string(b)), ok)
	}
	check := func(count int, present, absent string) {
		t.Helper()
		h := hostStatus(s.hosts)
		b, _ := os.ReadFile(h.Path)
		if !intact(h) || h.Count != count || !h.Enabled {
			t.Fatalf("table %+v %s", h, b)
		}
		found := func(d string) bool { return strings.Contains(string(b), "\n0.0.0.0 "+d+".example.org") }
		for _, d := range strings.Fields(present) {
			if !found(d) {
				t.Fatalf("missing %s in %s", d, b)
			}
		}
		for _, d := range strings.Fields(absent) {
			if found(d) {
				t.Fatalf("unexpected %s in %s", d, b)
			}
		}
	}
	if err := edit("!A.example.org.\nb.example.org\nc.example.org\nc.example.org"); err != nil {
		t.Fatal(err)
	}
	check(2, "b c", "a")
	for _, bad := range []string{"!a.example.org\na.example.org", "router.lan", "0.0.0.0 example.org", "http://test.org", "*.example.org"} {
		if edit(bad) == nil {
			t.Fatal("accepted invalid edit")
		}
	}
	if s.saveCustom(strings.NewReader(""), ok) == nil {
		t.Fatal("empty upload cleared editor")
	}
	if _, err := changeHosts(s.hosts, "merge", strings.NewReader("d.example.org"), ok); err != nil {
		t.Fatal(err)
	}
	check(3, "b c d", "a")
	if err := s.configureSources(1, []string{listA}, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("e.example.org\nc.example.org")), nil
	}, ok); err != nil {
		t.Fatal(err)
	}
	check(4, "b c d e", "a")
	if err := edit(""); err != nil {
		t.Fatal(err)
	}
	check(5, "a b c d e", "")
	if err := s.clearHosts(func() error { return errors.New("DNS offline") }); err == nil {
		t.Fatal("missing DNS failure")
	}
	check(5, "a b c d e", "")
	if err := s.clearHosts(ok); err != nil {
		t.Fatal(err)
	}
	p, e := s.read()
	if e != nil || p.Base != "" || len(p.URLs) != 1 || p.URLs[0] != listA || exists(s.base()) || hostStatus(s.hosts).Path != "" || !exists(access) {
		t.Fatal("clear boundaries", e)
	}
	if err := s.stop(); err != nil {
		t.Fatal(err)
	}
	if err := edit("!a.example.org"); err != nil {
		t.Fatal(err)
	}
	check(0, "", "a")
	if err := edit("b.example.org"); err != nil {
		t.Fatal(err)
	}
	check(1, "b", "a")
	if err := toggleHosts(s.hosts, false, ok); err != nil {
		t.Fatal(err)
	}
	if err := s.clearHosts(func() error { t.Fatal("unnecessary reload"); return nil }); err != nil || hostStatus(s.hosts).Path != "" {
		t.Fatal("disabled list remains")
	}
}

func TestMixedNewSources(t *testing.T) {
	d := t.TempDir()
	s := feedStore{d, d + "/hosts", d}
	if err := os.MkdirAll(s.hosts+"/active", 0755); err != nil {
		t.Fatal(err)
	}
	urls := []string{listA, listB, "https://third.example.org/file"}
	if err := s.configureSources(1, urls, false, nil); err != nil {
		t.Fatal(err)
	}
	err := s.refresh(func(u string) (io.ReadCloser, error) {
		switch u {
		case listA:
			return nil, &downloadProblem{"HTTP 404"}
		case listB:
			return io.NopCloser(strings.NewReader("tcp://dns.test\n[/example.org/]1.1.1.1")), nil
		}
		return io.NopCloser(strings.NewReader("ads.example.org\nADS.example.org")), nil
	}, func() error { return nil })
	p, e := s.read()
	if e != nil || err != nil || p.Records[0].Problem != "HTTP 404" || !strings.Contains(p.Records[1].Problem, "DNS") || hostStatus(s.hosts).Count != 1 {
		t.Fatal(e, err, p.Records)
	}
	for input, msg := range map[string]string{"tls://dns.example.org\n" + strings.Repeat("a", maxRuleBytes): "DNS", strings.Repeat("a", maxRuleBytes+1): "128 KiB", "": "为空"} {
		if _, err := (request{Op: "route-custom"}).readImport(strings.NewReader(input)); err == nil || !strings.Contains(err.Error(), msg) {
			t.Fatal("misleading rule import error", err)
		}
	}
}
