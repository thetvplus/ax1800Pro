package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestTruncatedRecovery(t *testing.T) {
	d := t.TempDir()
	cur, prev := d+"/current.json", d+"/previous.json"
	p := sampleProfile(t)
	p.Enabled = true
	if err := saveJSON(prev, p); err != nil {
		t.Fatal(err)
	}
	before := revisionOf(prev)
	if got, err := bootProfile(cur, "auto"); err != nil || got.Enabled || exists(cur) {
		t.Fatal("resurrected absent profile")
	}
	validate := func(profile) error { return nil }
	for _, bad := range []string{"{}", "null", `{"unsupported":true}`} {
		if save(cur, []byte(bad)) != nil {
			t.Fatal("fixture")
		}
		v := revisionOf(cur)
		if _, err := recoverProfile(cur, "auto", validate); err == nil || revisionOf(cur) != v {
			t.Fatal("overwrote a complete, incompatible profile")
		}
	}
	for _, mode := range []string{"auto", "last", "manual"} {
		if save(cur, []byte("{")) != nil {
			t.Fatal("fixture")
		}
		v := revisionOf(cur)
		deny := errors.New("rejected")
		if _, err := recoverProfile(cur, mode, func(profile) error { return deny }); err != deny || revisionOf(cur) != v {
			t.Fatal("committed before validation")
		}
		got, err := recoverProfile(cur, mode, validate)
		if err != nil || got.Enabled != (mode == "auto") || revisionOf(prev) != before {
			t.Fatalf("mode %s, %v", mode, err)
		}
		v = revisionOf(cur)
		if check, err := bootProfile(cur, mode); err != nil || !sameProfile(got, check) || revisionOf(cur) != v {
			t.Fatal("normal boot wrote configuration")
		}
	}
	if save(prev, []byte("[")) != nil || save(cur, []byte("{")) != nil {
		t.Fatal("fixture")
	}
	if _, err := recoverProfile(cur, "auto", validate); err == nil {
		t.Fatal("accepted damaged backup")
	}
}

func TestInterruptedHostsUpdate(t *testing.T) {
	for _, state := range []string{"same", "truncated", "missing", "committed", "disabled", "both bad"} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			main, old := dir+"/active/block", dir+"/.previous"
			reload := func() error { return nil }
			if _, e := changeHosts(dir, "replace", strings.NewReader("one.example.org"), reload); e != nil {
				t.Fatal(e)
			}
			v := revisionOf(main)
			if recoverHosts(dir) != nil || revisionOf(main) != v {
				t.Fatal("normal boot rewrote rules")
			}
			if e := os.Link(main, old); e != nil {
				t.Fatal(e)
			}
			var e error
			switch state {
			case "truncated", "both bad":
				raw, err := os.ReadFile(main)
				if err != nil {
					t.Fatal(err)
				}
				e = save(main, raw[:len(raw)-4])
				if state == "both bad" && save(old, []byte("# AX ")) != nil {
					t.Fatal("fixture")
				}
			case "missing":
				e = os.Remove(main)
			case "disabled":
				e = os.Rename(main, dir+"/disabled")
			case "committed":
				other := t.TempDir()
				if _, e = changeHosts(other, "replace", strings.NewReader("two.example.org"), reload); e == nil {
					e = os.Rename(other+"/active/block", main)
				}
			}
			if e != nil {
				t.Fatal(e)
			}
			e = recoverHosts(dir)
			if state == "both bad" {
				if e == nil || !exists(old) {
					t.Fatal("published invalid rules")
				}
				return
			}
			if e != nil || exists(old) {
				t.Fatalf("recovery: %v", e)
			}
			h := hostStatus(dir)
			if !intact(h) || h.Enabled == (state == "disabled") {
				t.Fatal("invalid active table or switch")
			}
			b, _ := os.ReadFile(h.Path)
			if strings.Contains(string(b), "two.example.org") != (state == "committed") {
				t.Fatal("chose wrong generation")
			}
		})
	}
}

func TestStageSweep(t *testing.T) {
	d := t.TempDir()
	for _, name := range []string{".ax-12", ".ax-123.cfg", ".ax-upload", ".ax-4294967296", "keep"} {
		if err := save(d+"/"+name, []byte("ok")); err != nil {
			t.Fatal(err)
		}
	}
	if os.Mkdir(d+"/.ax-98", 0700) != nil || os.Symlink("keep", d+"/.ax-99") != nil {
		t.Fatal("fixture")
	}
	cleanStages(d)
	entries, err := os.ReadDir(d)
	if err != nil || len(entries) != 6 || exists(d+"/.ax-12") {
		t.Fatal("unexpected cold boot cleanup")
	}
}

func TestClearSurvivesStaleBackup(t *testing.T) {
	d := t.TempDir()
	s := feedStore{d, d, d}
	reload := func() error { return nil }
	if _, err := changeHosts(d, "replace", strings.NewReader("one.example.org"), reload); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(d+"/active/block", d+"/.previous"); err != nil {
		t.Fatal(err)
	}
	if s.clearHosts(reload) != nil || recoverHosts(d) != nil || exists(d+"/active/block") || exists(d+"/.previous") {
		t.Fatal("clear resurrected an old table")
	}
}
