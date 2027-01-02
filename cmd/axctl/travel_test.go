package main

import (
	"crypto/sha256"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func testDriveLogin() driveAuth {
	c := credentials{Digest: sha256.Sum256([]byte("test-only")), Volume: "test"}
	return driveAuth{load: func() (credentials, bool) { return c, true }, replace: func(old, next credentials) error {
		if old != c {
			return staleErr
		}
		c = next
		return nil
	}}
}
func TestDrivePasswordAndMove(t *testing.T) {
	root, e := os.OpenRoot(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	d := &cloud{addr: driveAddr, root: root, auth: testDriveLogin(), busy: make(chan bool, 1), space: func() (uint64, bool) { return reserve * 2, true }}
	key := "test-only"
	request := func(path, body string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "https://"+driveAddr+path, strings.NewReader(body))
		r.SetBasicAuth("disk", key)
		r.Header.Set("Origin", "https://"+driveAddr)
		r.Header.Set("X-AX-Drive", "1")
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s got %d want %d: %s", path, w.Code, want, w.Body)
		}
	}
	request("/password", `{"current":"wrong","password":"047219"}`, 400)
	request("/password", `{"current":"test-only","password":""}`, 400)
	request("/password", `{"current":"test-only","password":"047219"}`, 204)
	old, _ := d.auth.load()
	if old.Rounds != rounds || old.Salt == [16]byte{} {
		t.Fatal("unsalted")
	}
	request("/folder?path=lost", "", 401)
	d.auth.retry = time.Time{}
	key = "047219"
	request("/folder?path=a", "", 201)
	request("/file?path=a/a", "ok", 201)
	request("/file?path=b", "original", 201)
	request("/move?path=a/a&to=b", "", 409)
	request("/move?path=a&to=a/b", "", 400)
	request("/move?path=a&to=../a", "", 400)
	request("/move?path=a/a&to=.secret", "", 400)
	request("/move?path=a/a&to=c", "", 204)
	request("/move?path=a&to=folder", "", 204)
	request("/move?path=c&to=folder/new", "", 204)
	for name, want := range map[string]string{"folder/new": "ok", "b": "original"} {
		if b, e := root.ReadFile(name); e != nil || string(b) != want {
			t.Error("move damaged data")
		}
	}
	updated, e := newPassword("test", "0")
	if e != nil || d.auth.replace(old, updated) != nil {
		t.Fatal("admin reset")
	}
	request("/remove?path=b", "", 401)
	if d.auth.replace(old, old) == nil {
		t.Fatal("stale rotation")
	}
}
func TestDrivePasswordLimits(t *testing.T) {
	for _, key := range []string{"", strings.Repeat("1", maxPasswordChars+1), "\xff", "a\nb"} {
		if _, err := newPassword("test", key); err == nil {
			t.Fatal("invalid password accepted")
		}
	}
	for _, key := range []string{"0", "  密 码 #?! ", strings.Repeat("🔐", maxPasswordChars)} {
		c, err := newPassword("test", key)
		if err != nil {
			t.Fatal(err)
		}
		a := driveAuth{load: func() (credentials, bool) { return c, true }}
		if _, code := a.login(key); code != 0 {
			t.Fatal("login failed", code)
		}
		if _, code := a.login(key + "x"); code != 401 {
			t.Fatal("unexpected match")
		}
	}
}

func TestTravel(t *testing.T) {
	w := radioMap{"radio0": {Band: "5g", Disabled: "0"}, "radio1": {Band: "2g", Disabled: "0"},
		"default_radio0": {Mode: "sta", Device: "radio0", Network: "wwan", SSID: "remote", Disabled: "0"},
		"default_radio1": {Mode: "ap", Device: "radio1", Network: "lan", SSID: "hotspot", Key: "demo-key", Encryption: "psk2", Disabled: "0"},
		"ax_wired":       {Mode: "ap", Device: "radio0", Network: "lan", SSID: "hotspot", Key: "demo-key", Encryption: "psk2", Disabled: "1"}}
	n := radioMap{"wan": {Auto: "1", Proto: "dhcp"}, "wwan": {Auto: "1", Proto: "dhcp"}}
	for _, wired := range []bool{true, false, true} {
		diff, radio := radioPlan(w, n, wired)
		if len(diff) != 4 || (radio == "radio0") != wired {
			t.Fatal(diff)
		}
		for k, v := range diff {
			id := strings.TrimSuffix(k, ".disabled")
			s := w[id]
			s.Disabled = v
			w[id] = s
		}
		if d, _ := radioPlan(w, n, wired); len(d) > 0 {
			t.Fatal("redundant flash write")
		}
		if w["ax_wired"].Disabled == w["default_radio0"].Disabled || w["default_radio1"].Disabled != w["default_radio0"].Disabled {
			t.Fatal("radio conflict")
		}
	}
	n["wan"] = radioSection{Auto: "0", Proto: "dhcp"}
	if d, _ := radioPlan(w, n, false); d != nil {
		t.Fatal("manual override lost")
	}
	var s travelState
	now := time.Now()
	for _, b := range []bool{true, false, true, false, false, true, true} {
		if s.ready(now, b, "a") {
			t.Fatal("flapping")
		}
	}
	if !s.ready(now, true, "a") {
		t.Fatal("stable")
	}
	s.last = now
	for i := range 10 {
		if s.ready(now.Add(time.Duration(i)*time.Second), false, "b") {
			t.Fatal("cooldown")
		}
	}
	if !s.ready(now.Add(16*time.Second), false, "b") {
		t.Fatal("recovery")
	}
	route := "wan 00000000 0100A8C0 0003 0 0 5 00000000"
	if !wiredDefault(route) || wiredDefault("w"+route) || wiredDefault(strings.Replace(route, "0100A8C0", "00000000", 1)) {
		t.Fatal("bad route")
	}
}
