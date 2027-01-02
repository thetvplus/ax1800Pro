package main

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestDrivePowerFixture is the request side of tests/drive-power.sh.
// The outer harness snapshots a disposable ext4 volume immediately after
// the response. A normal test run never requires a mount or privileges.
func TestDrivePowerFixture(t *testing.T) {
	op := os.Getenv("AX_DRIVE_POWER_CASE")
	if op == "" {
		t.Skip("requires the isolated drive-power.sh filesystem")
	}
	dir, err := os.MkdirTemp(os.Getenv("AX_DRIVE_POWER_DIR"), "case-")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("docs", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("docs/old", []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	// Use the same isolated volume for the controller's persistent settings.
	// No router service or real configuration path is used by these cases.
	feeds := feedStore{dir + "/docs", dir, dir}
	nodes := nodeStore{dir + "/docs", dir}
	reload := func() error { return nil }
	switch op {
	case "profile-recover":
		p := sampleProfile(t)
		p.Enabled = false
		if err = saveJSON(dir+"/docs/previous.json", p); err == nil {
			err = save(dir+"/docs/current.json", []byte("{"))
		}
	case "hosts-recover":
		if _, err = changeHosts(dir, "replace", strings.NewReader("block.example.org"), reload); err == nil {
			err = os.Rename(dir+"/active/block", dir+"/.previous")
		}
		if err == nil {
			err = save(dir+"/active/block", []byte("# AX "))
		}
	case "feeds-stop":
		err = feeds.configureSources(1, []string{listA}, false, nil)
	case "nodes-stop":
		err = nodes.configure(listA, 1)
	case "drive-key":
		err = save(dir+"/docs/drive.key", []byte("placeholder"))
	case "hosts-on", "hosts-off", "hosts-clear":
		_, err = changeHosts(dir, "replace", strings.NewReader("block.example.org"), reload)
		if err == nil && op == "hosts-on" {
			err = toggleHosts(dir, false, reload)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	// Commit only the baseline. No sync after the request by the harness.
	for _, path := range []string{dir + "/docs/old", dir + "/docs", dir, os.Getenv("AX_DRIVE_POWER_DIR")} {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if f.Sync() != nil || f.Close() != nil {
			t.Fatal("could not sync the test baseline")
		}
	}
	switch op {
	case "profile-recover":
		_, err = recoverProfile(dir+"/docs/current.json", "manual", func(profile) error { return nil })
	case "hosts-recover":
		err = recoverHosts(dir)
	case "feeds-stop":
		err = feeds.stop()
	case "nodes-stop":
		err = nodes.stop()
	case "drive-key":
		err = removeSetting(dir + "/docs/drive.key")
	case "exit-hint":
		s := sample{
			checkResult: checkResult{When: 1800000000, Choice: 1},
			Pool:        strings.Repeat("a", 32),
			History:     []quality{{At: 1}, {At: 1800000000, Good: 2}},
		}
		s.writeHint(dir+"/docs/exit-hint.json", hintClock{}, true)
	case "hosts-on", "hosts-off":
		err = toggleHosts(dir, op == "hosts-on", reload)
	case "hosts-clear":
		err = feeds.clearHosts(reload)
	default:
		testDriveRequest(t, root, op)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func testDriveRequest(t *testing.T, root *os.Root, op string) {
	d := &cloud{addr: driveAddr, root: root, auth: testDriveLogin(), busy: make(chan bool, 1),
		space: func() (uint64, bool) { return 2 * reserve, true }}
	path, want := "", 201
	switch op {
	case "file":
		path = "/file?path=docs/new"
	case "folder":
		path = "/folder?path=docs/newdir"
	case "move":
		path, want = "/move?path=docs/old&to=moved", 204
	case "remove":
		path, want = "/remove?path=docs/old", 204
	default:
		t.Fatal("unexpected operation")
	}
	r := httptest.NewRequest("POST", "https://"+driveAddr+path, strings.NewReader("committed"))
	r.SetBasicAuth("disk", "test-only")
	r.Header.Set("Origin", "https://"+driveAddr)
	r.Header.Set("X-AX-Drive", "1")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("response %d, want %d", w.Code, want)
	}
}
