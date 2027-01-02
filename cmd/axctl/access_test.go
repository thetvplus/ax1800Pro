package main

import (
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const lanIP = "192.168.2.1"
const driveAddr = lanIP + ":8443"

// On the board, exercise the actual alias as well as the fallback address.
// All authentication and file operations use disposable fixtures.
func TestLocalDriveOrigin(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	d := &cloud{addr: driveAddr, root: root, auth: testDriveLogin(), busy: make(chan bool, 1),
		space: func() (uint64, bool) { return reserve * 2, true }}
	check := func(host, origin, folder string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "https://"+host+"/folder?path="+folder, nil)
		r.SetBasicAuth("disk", "test-only")
		r.Header.Set("Origin", "https://"+origin)
		r.Header.Set("X-AX-Drive", "1")
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("unexpected response %d for %s", w.Code, folder)
		}
	}
	check(driveAddr, lanIP, "admin", 403)
	check(driveAddr, driveAddr, "via-ip", 201)
	if name := savedName(accessFile); name != "" {
		alias := name + ":8443"
		check(alias, driveAddr, "other-origin", 403)
		check(alias, name, "admin-origin", 403)
		check(alias, alias, "via-domain", 201)
		t.Log("alias and IP both verified")
	}
}

func TestLocalDomain(t *testing.T) {
	for _, bad := range []string{"", " wpad ", "localhost", "isatap.lan", "-foo", "foo-", "x.y.lan", "x.lan:443", "ab\ncd", "x.lan/drive", "box.com", "https://home.lan", strings.Repeat("a", 64)} {
		if localName(bad) != "" {
			t.Fatal("accepted", bad)
		}
	}
	for _, ok := range []string{"tvr.lan", " TVR.LAN ", "tvr"} {
		if localName(ok) != "tvr.lan" {
			t.Fatal(ok)
		}
	}
	if !driveHost(driveAddr, driveAddr, "") || !driveHost("TVR.lan:8443", driveAddr, "tvr.lan") {
		t.Fatal("valid Host rejected")
	}
	for _, bad := range []string{"tvr.lan", "tvr.lan:443", "tvr.lan.evil:8443", "x.tvr.lan:8443", "192.168.2.2:8443", ":8443"} {
		if driveHost(bad, driveAddr, "tvr.lan") || driveHost(bad, driveAddr, "") {
			t.Fatal("unexpected Host", bad)
		}
	}
	file := filepath.Join(t.TempDir(), "access")
	count := 0
	reload := func() error { count++; return nil }
	lookup := func(name string) ([]net.IP, error) {
		if name == "busy.lan" {
			return []net.IP{net.ParseIP("192.168.2.10")}, nil
		}
		if name == savedName(file) && name != "miss.lan" {
			return []net.IP{net.ParseIP(lanIP)}, nil
		}
		return nil, nil
	}
	if changeName(file, lanIP, "busy", lookup, reload) == nil || count != 0 {
		t.Fatal("overrode local device")
	}
	if changeName(file, lanIP, "miss", lookup, reload) == nil || count != 2 || exists(file) {
		t.Fatal("unconfirmed alias retained")
	}
	if err := changeName(file, lanIP, "Tvr", lookup, reload); err != nil {
		t.Fatal(err)
	}
	if st, e := os.Stat(file); e != nil || st.Mode().Perm() != 0644 {
		t.Fatal("dnsmasq cannot read alias")
	}
	if changeName(file, lanIP, "tvr.lan", lookup, reload) != nil || count != 3 {
		t.Fatal("unchanged alias triggered reload")
	}
	if changeName(file, lanIP, "new", lookup, func() error {
		count++
		if count == 4 {
			return errors.New("failure")
		}
		return nil
	}) == nil || savedName(file) != "tvr.lan" || count != 5 {
		t.Fatal("reload failure lost alias")
	}
	if err := changeName(file, lanIP, "new", lookup, reload); err != nil || savedName(file) != "new.lan" {
		t.Fatal("rename", err)
	}
}

func TestLANMigration(t *testing.T) {
	file := filepath.Join(t.TempDir(), "access")
	const next = "192.168.33.1"
	if err := writeRecord(file, lanIP, "router.lan"); err != nil {
		t.Fatal(err)
	}
	count := 0
	notify := func() error { count++; return nil }
	for _, addr := range []string{"", lanIP, "127.0.0.1", "203.0.113.8", "0.0.0.0", "::1"} {
		_ = readdress(file, addr, notify)
		if ip, _ := accessRecord(file); ip != lanIP || count != 0 {
			t.Fatal("unexpected address", addr)
		}
	}
	if readdress(file, next, func() error { return errors.New("busy") }) == nil {
		t.Fatal("erroneous success")
	}
	if ip, _ := accessRecord(file); ip != lanIP {
		t.Fatal("lost old address")
	}
	for _, addr := range []string{next, next, lanIP} {
		if e := readdress(file, addr, notify); e != nil {
			t.Fatal(e)
		}
		if ip, name := accessRecord(file); ip != addr || name != "router.lan" {
			t.Fatal("alias mismatch", ip, name)
		}
	}
	if count != 2 {
		t.Fatal("redundant DNS reload")
	}
}
