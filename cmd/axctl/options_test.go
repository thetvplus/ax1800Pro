package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestOnlyCountLANFailures(t *testing.T) {
	for _, bad := range []string{"[TCP] dial AX-OUT 192.168.1.2:1234 --> example.org:443 error",
		"[UDP] dial DIRECT 10.0.0.8:4130 --> example.org:443 error", "AX-OUT miss 1", "AX-OUT miss 0123456789abcdef extra",
		"AX-OUT miss 0123456789abcdeg", "AX-OUT miss -123456789012345"} {
		if _, ok := failureTag(bad); ok {
			t.Fatal("accepted unrelated or malformed event", bad)
		}
	}
	if tag, ok := failureTag("AX-OUT miss 0123456789abcdef"); !ok || tag != 0x0123456789abcdef {
		t.Fatal("private marker")
	}
}
func TestFailureDiversity(t *testing.T) {
	start := time.Unix(1800000000, 0)
	var f failureWindow
	for i := range 2000 {
		if f.add(uint64(i%2), start.Add(time.Duration(i)*time.Millisecond)) {
			t.Fatal("two sites triggered a probe")
		}
	}
	if !f.add(2, start.Add(2*time.Second)) {
		t.Fatal("three different recent sites missed")
	}
	if f.add(0, start.Add(3*time.Second)) || f.add(1, start.Add(4*time.Second)) || f.add(2, start.Add(64*time.Second)) {
		t.Fatal("old evidence survived a minute or a confirmed burst")
	}
	if f.add(1, start.Add(65*time.Second)) || !f.add(3, start.Add(66*time.Second)) {
		t.Fatal("sliding window")
	}
}
func TestRecheckBudget(t *testing.T) {
	start := time.Unix(1800000000, 0)
	var g faultBudget
	now := start
	for _, want := range []time.Duration{5, 10, 20, 30, 30} {
		if !g.ready(now, now, 0) {
			t.Fatal("stuck")
		}
		g.finish(now, errHealthyExit)
		now = now.Add(want * time.Minute)
		if g.ready(now.Add(-time.Second), now.Add(-time.Second), 0) {
			t.Fatal("early false-alarm check")
		}
	}
	g.finish(now, nil)
	if g.ready(now.Add(4*time.Minute), now.Add(4*time.Minute), now.Add(time.Minute).Unix()) {
		t.Fatal("manual check erased fault cooldown")
	}
	now = now.Add(5 * time.Minute)
	if !g.ready(now, now, 0) || g.ready(now, now.Add(-61*time.Second), 0) || g.ready(now, now, now.Add(-time.Minute).Unix()) {
		t.Fatal("fresh signal, stale signal or manual check")
	}
}
func TestFaultRetestBudget(t *testing.T) {
	for _, auto := range []bool{false, true} {
		p := testPool(5)
		p.Auto = auto
		if auto {
			p = testPool(69)
		}
		for _, live := range []int{200, 2400, 0} {
			var mu sync.Mutex
			seen := map[int]int{}
			s, e := p.measureExit(2, sample{}, true, func(i int) int {
				mu.Lock()
				defer mu.Unlock()
				seen[i]++
				if i == 2 {
					return live
				}
				return 100
			})
			if live > 0 && (e != errHealthyExit || len(seen) != 1) {
				t.Fatalf("healthy exit caused extra work %v %v", seen, e)
			}
			if live == 0 && (e != nil || s.Choice == 2 || s.Choice < 0 || len(seen) > 5 || len(seen) < 2) {
				t.Fatalf("bad recovery %v %v", seen, e)
			}
			for _, n := range seen {
				if n != 1 {
					t.Fatal("exit checked twice")
				}
			}
		}
	}
}
func TestFaultStorm(t *testing.T) {
	start := time.Unix(1800000000, 0)
	var g faultBudget
	var w failureWindow
	var probes []int
	// Three failing destinations per second, but the exit always answers.
	for i := range 3600 {
		t0 := start.Add(time.Duration(i) * time.Second)
		for dst := range 3 {
			if w.add(uint64(dst), t0) && g.ready(t0, t0, 0) {
				probes = append(probes, i)
				g.finish(t0, errHealthyExit)
			}
		}
	}
	if !reflect.DeepEqual(probes, []int{0, 300, 900, 2100}) {
		t.Fatal("unexpected fault probes", probes)
	}
	p := testPool(69)
	s, err := p.measureExit(0, sample{}, true, func(i int) int { return 0 })
	if err != nil || s.Choice != -1 || len(s.Slots) != probeBudget {
		t.Fatal("outage must not force a switch")
	}
}

func TestPriority(t *testing.T) {
	a := single(0)
	if a.Minutes != 240 || !a.valid(1) {
		t.Fatal(a)
	}
	a.Order = []int{0, 1, 2, 3, 4}
	for _, minutes := range []int{4, 5, 60, 4320, 4321} {
		a.Minutes = minutes
		if a.valid(5) != (minutes >= 5 && minutes <= 4320) {
			t.Fatal(minutes)
		}
	}
	a.Minutes = 60
	for _, tc := range []struct {
		input  []int
		want   int
		trials int
	}{
		{[]int{0, 210, 90, 0, 0}, 1, 2},
		{[]int{351, 700, 0, 210, 130}, 3, 4},
		{[]int{350, 120, 110, 90, 50}, 0, 1},
		{[]int{520, 430, 770, 450, 0}, 1, 5},
		{[]int{0, 0, 0, 0, 0}, -1, 5},
		{[]int{0, 0, 0, 0, 330}, 4, 5},
	} {
		i := 0
		chosen, d := choose(a, func(index int) int { i++; return tc.input[index] })
		if chosen != tc.want || i != tc.trials || i < 5 && d[i] != -1 {
			t.Fatal(chosen, d, i)
		}
	}
	a.Order = []int{0, 0}
	if a.valid(5) {
		t.Fatal("duplicate")
	}
	a.Order = []int{0, 1, 2, 3, 4, 5}
	if a.valid(6) {
		t.Fatal("six slots")
	}
	p, _, _ := parseProfile([]byte(example))
	p.Plan = single(0)
	p.Plan.Order = []int{0, 1}
	p.Enabled = true
	q := profile{Nodes: []node{p.Nodes[1], p.Nodes[0]}}
	if remap(p, &q) != nil || !reflect.DeepEqual(q.Plan.Order, []int{1, 0}) {
		t.Fatal("reordered subscription")
	}
	q.Nodes = []node{{"name": "new"}}
	if remap(p, &q) == nil {
		t.Fatal("lost selection")
	}
}
func TestClockTransitions(t *testing.T) {
	path := t.TempDir() + "/proxy.json"
	p := sampleProfile(t)
	p.Enabled = true
	if err := saveJSON(path, p); err != nil {
		t.Fatal(err)
	}
	var clock proxyClock
	check := func(open, running, pending, want bool) {
		t.Helper()
		next, change := clock.transition(path, open, running, pending)
		if change != want || change && next.Enabled != p.Enabled {
			t.Fatal("incorrect scheduled transition", change, next.Enabled)
		}
	}
	check(true, true, false, false)
	check(true, true, false, false)
	check(false, true, false, true)
	check(false, false, false, false)
	check(true, false, false, true)
	check(true, true, true, true)
	p.Enabled = false
	if err := saveJSON(path, p); err != nil {
		t.Fatal(err)
	}
	check(true, true, false, true)
	check(true, false, false, false)
}

func TestOvernightWindow(t *testing.T) {
	a := single(0)
	a.From = "22:00"
	a.To = "06:00"
	s := slot{1, a.From, a.To}
	monday := time.Date(2025, 1, 6, 0, 0, 0, 0, time.FixedZone("CN", 8*3600))
	for _, tc := range []struct {
		hour          int
		open, allowed bool
	}{
		{0, false, true}, {6, false, false}, {21, false, false}, {22, true, true}, {25, true, true}, {30, false, false}, {46, false, true}} {
		stamp := monday.Add(time.Duration(tc.hour) * time.Hour).UTC()
		if s.open(stamp) != tc.open || a.allowed(stamp) != tc.allowed {
			t.Fatal(tc.hour)
		}
	}
	if !(slot{}).open(monday) || !(slot{1, "00:00", "00:00"}).open(monday) || (slot{128, "01:00", "01:00"}).valid() || (slot{127, "24:00", "00:00"}).valid() {
		t.Fatal("invalid schedule")
	}
}
func TestSplit(t *testing.T) {
	lines := []string{"DOMAIN-SUFFIX,example.org,PROXY", "IP-CIDR,10.2.3.0/24,DIRECT,no-resolve", "MATCH,REJECT"}
	for _, b := range [][]byte{[]byte(strings.Join(lines, "\n")), marshal(node{"rules": lines})} {
		v, e := customRules(b)
		if e != nil || !reflect.DeepEqual(v, lines) {
			t.Fatal(v, e)
		}
	}
	for _, s := range []string{"MATCH,PROXY\nMATCH,DIRECT", "RULE-SET,unknown,DIRECT", "DOMAIN,invalid,DIRECT", "IP-CIDR,1.2.3.4,PROXY", "NETWORK,invalid,DIRECT", "DST-PORT,0,DIRECT"} {
		if _, e := customRules([]byte(s)); e == nil {
			t.Fatal(s)
		}
	}
	v, n, m, e := readRules([]string{"DOMAIN,a.example.org,Group", "RULE-SET,test,DIRECT", "SRC-PORT,123,REJECT"}, map[string]string{"Group": "PROXY"}, false)
	if e != nil || n != 1 || m != 1 || v[0] != "DOMAIN,a.example.org,PROXY" || v[2] != "MATCH,PROXY" {
		t.Fatal(v, n, m, e)
	}
}
func TestMihomoUnixSelection(t *testing.T) {
	bin := os.Getenv("TEST_MIHOMO")
	if bin == "" {
		t.Skip("set TEST_MIHOMO")
	}
	p, _, _ := parseProfile([]byte(example))
	// These two local HTTP proxy fixtures never connect anywhere. One returns
	// the expected code, the other simulates an unavailable upstream.
	p.Nodes = nil
	for _, code := range []int{503, 204} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "CONNECT" {
				w.WriteHeader(400)
				return
			}
			c, rw, e := w.(http.Hijacker).Hijack()
			if e != nil {
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(3 * time.Second))
			fmt.Fprint(c, "HTTP/1.1 200 Connection established\r\n\r\n")
			req, e := http.ReadRequest(rw.Reader)
			if e != nil || req.Method != "HEAD" {
				return
			}
			time.Sleep(20 * time.Millisecond)
			fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nConnection: close\r\n\r\n", code, http.StatusText(code))
		}))
		defer s.Close()
		addr, port, e := net.SplitHostPort(s.Listener.Addr().String())
		if e != nil {
			t.Fatal(e)
		}
		n, _ := strconv.Atoi(port)
		p.Nodes = append(p.Nodes, node{"name": label(len(p.Nodes)), "type": "http", "server": addr, "port": n})
	}
	p.Plan = single(0)
	p.Plan.Order = []int{0, 1}
	p.Routes.Mode = "global"
	c := config(p)
	delete(c, "dns")
	delete(c, "tproxy-port")
	d := t.TempDir()
	if e := save(d+"/config.yaml", marshal(c)); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(bin, "-d", d)
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() {
		if cmd.Process != nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	client := localAPI(d + "/control.sock")
	if !waitFor(func() bool { return client.active() == 0 }, 5*time.Second) {
		t.Fatal("controller unavailable")
	}
	chosen, observed := choose(p.Plan, func(i int) int { return client.delay(i, "http://example.invalid/generate_204") })
	if chosen != 1 || observed[0] != 0 || observed[1] < 1 {
		t.Fatal("failed to distinguish unreachable node", chosen, observed)
	}
	p.Plan.Auto = true
	s, err := client.measure(p.Plan, "http://example.invalid/generate_204", sample{}, false)
	if err != nil || s.Choice != chosen || client.active() != 0 || client.applyChoice(s.Choice) != nil || client.active() != chosen {
		t.Fatal("automatic failover did not select the live node", s, err)
	}
	if _, err := client.measure(p.Plan, "http://example.invalid/generate_204", s, true); err != errHealthyExit || client.active() != chosen {
		t.Fatal("healthy signal changed the exit", err)
	}
	// Reorder priorities without touching this running selector. The same
	// AX-2 now appears at P1. Probe and selection must both use its alias.
	p.Enabled = true
	p.Plan.Auto = false
	next := p
	next.Plan.Order = []int{1, 0}
	mapped, _, ok := hotOrder(p, next, watchPlan{plan: p.Plan}, chosen)
	hot := client
	hot.aliases = mapped.Aliases
	if !ok || hot.active() != 0 || hot.delay(0, "http://example.invalid/generate_204") <= 0 ||
		hot.delay(1, "http://example.invalid/generate_204") != 0 || client.active() != chosen {
		t.Fatal("reorder changed the active endpoint or measured the wrong one")
	}
	if !hot.selectIndex(1) || client.active() != 0 || !hot.selectIndex(0) || client.active() != chosen {
		t.Fatal("priority was used as a physical alias")
	}
	p.Plan.Auto = true
	if !client.selectIndex(0) {
		t.Fatal("reset fixture")
	}
	urgent, err := client.measure(p.Plan, "http://example.invalid/generate_204", s, true)
	if err != nil || urgent.Choice != chosen || client.applyChoice(urgent.Choice) != nil || client.active() != chosen {
		t.Fatal("fault check failed to validate a replacement", err)
	}
	// Simulate procd restarting just the core after a failure. The preferred
	// endpoint is down, and the next scheduled probe could be 72 hours away.
	cmd.Process.Kill()
	cmd.Wait()
	cmd = exec.Command(bin, "-d", d)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return client.active() >= 0 }, 5*time.Second) || client.active() != 1 {
		t.Fatal("core restart forgot the working fallback")
	}
	if !client.selectIndex(0) || client.active() != 0 {
		t.Fatal("could not select recovered first node")
	}
	cmd.Process.Kill()
	cmd.Wait()
	// Empty RAM cache as after a cold start. The remembered node must
	// start first without changing the logical order of the AX-n aliases.
	client.client.CloseIdleConnections()
	if err := os.Remove(d + "/cache.db"); err != nil {
		t.Fatal(err)
	}
	preferExit(c["proxy-groups"].([]node)[0]["proxies"].([]string), p, exitID(p.Nodes[1]))
	if err := save(d+"/config.yaml", marshal(c)); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(bin, "-d", d)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if !waitFor(func() bool { return client.active() >= 0 }, 5*time.Second) || client.active() != 1 {
		t.Fatal("cold start lost the saved exit")
	}
}
func TestMountSafety(t *testing.T) {
	ok := "99 22 179:24 / /mnt/axdata rw,nodev,noexec,nosuid,relatime - ext4 /dev/mmcblk0p24 rw"
	if dataDevice(ok) != "/dev/mmcblk0p24" {
		t.Fatal("expected data volume")
	}
	for _, remove := range []string{"noexec", "nodev", "nosuid", "axdata", "mmcblk0p", "ext4", "rw"} {
		if dataDevice(strings.ReplaceAll(ok, remove, "")) != "" {
			t.Fatal(remove)
		}
	}
	if os.Getenv("TEST_OPENWRT") == "1" {
		if _, e := tls.X509KeyPair(certBytes("/etc/uhttpd.crt", "CERTIFICATE"), certBytes("/etc/uhttpd.key", "EC PRIVATE KEY")); e != nil {
			t.Fatal(e)
		}
		if driveReady() {
			t.Fatal("lab VM has no drive")
		}
	}
}
func TestDriveFragmentedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// A single bounded write may arrive in several TLS records.
		var parts []io.Reader
		for i := 0; i < 9; i++ {
			parts = append(parts, strings.NewReader(strings.Repeat("x", 4096)))
		}
		deadlines := 0
		p := transfer(io.MultiReader(parts...), func(time.Time) error { deadlines++; return nil })
		buf := make([]byte, 1<<16)
		start := time.Now()
		if n, err := p.Read(buf); n != 32768 || err != nil || deadlines != 8 {
			t.Fatalf("chunk %d, err %v, deadlines %d", n, err, deadlines)
		}
		if time.Since(start) < time.Second/128 {
			t.Fatal("chunk exceeded 4 MiB/s")
		}
		if tail, err := io.ReadAll(p); err != nil || len(tail) != 4096 {
			t.Fatal("short final read lost")
		}
	})
}

func TestDriveNoCatchUpBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var until time.Time
		p := transfer(strings.NewReader(strings.Repeat("x", 2<<20)), func(v time.Time) error {
			until = v
			return nil
		})
		for i := 0; i < 2; i++ {
			start := time.Now()
			if n, err := io.CopyN(io.Discard, p, 1<<20); n != 1<<20 || err != nil {
				t.Fatal(n, err)
			}
			if elapsed := time.Since(start); elapsed < time.Second/4 {
				t.Fatalf("1 MiB in %v after %d pauses", elapsed, i)
			}
			if until.Sub(time.Now()) < 44*time.Second || until.Sub(time.Now()) > 45*time.Second {
				t.Fatal("missing idle timeout")
			}
			time.Sleep(10 * time.Second)
		}
		time.Sleep(44 * time.Minute)
		if _, err := p.Read(make([]byte, 1)); err != io.EOF || !until.Equal(p.end) {
			t.Fatal("idle deadline extended past transfer limit", until, err)
		}
	})
}

func TestInterruptedUploadReleasesDrive(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	d := &cloud{addr: driveAddr, root: root, auth: testDriveLogin(), busy: make(chan bool, 1),
		space: func() (uint64, bool) { return 2 * reserve, true }}
	upload := func(extra int64, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "https://"+driveAddr+"/file?path=data", strings.NewReader("contents"))
		r.SetBasicAuth("disk", "test-only")
		r.Header.Set("Origin", "https://"+driveAddr)
		r.Header.Set("X-AX-Drive", "1")
		r.ContentLength += extra
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != want || len(d.busy) != 0 {
			t.Fatalf("got %d, slot occupied: %v", w.Code, len(d.busy) > 0)
		}
		if _, e := root.Stat(".ax-upload"); !os.IsNotExist(e) {
			t.Fatal("upload staging file left behind")
		}
	}
	upload(1, 500)
	if _, err := root.Stat("data"); !os.IsNotExist(err) {
		t.Fatal("partial upload committed")
	}
	upload(0, 201)
}

func TestDrive(t *testing.T) {
	dir := t.TempDir()
	root, e := os.OpenRoot(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	free := uint64(2 << 30)
	mounted := true
	d := &cloud{addr: driveAddr, root: root, auth: testDriveLogin(), busy: make(chan bool, 1), page: []byte("index"), space: func() (uint64, bool) { return free, mounted }}
	request := func(method, path, body string, auth, origin bool, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, "https://"+driveAddr+path, strings.NewReader(body))
		if auth {
			r.SetBasicAuth("disk", "test-only")
		}
		if origin {
			r.Header.Set("Origin", "https://"+driveAddr)
			r.Header.Set("X-AX-Drive", "1")
		}
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d %q want %d", method, path, w.Code, w.Body.String(), want)
		}
		return w.Body.String()
	}
	request("GET", "/", "", false, false, 401)
	request("POST", "/file?path=bad", "data", true, false, 403)
	request("POST", "/folder?path=docs", "", true, true, 201)
	request("POST", "/file?path=docs/test", "data", true, true, 201)
	request("POST", "/file?path=docs/test", "wrong", true, true, 409)
	mounted = false
	request("GET", "/file?path=docs/test", "", true, false, 503)
	request("POST", "/remove?path=docs/test", "", true, true, 503)
	mounted = true
	if request("GET", "/file?path=docs/test", "", true, false, 200) != "data" {
		t.Fatal("contents")
	}
	var listing struct{ Items []node }
	if json.Unmarshal([]byte(request("GET", "/list?path=docs", "", true, false, 200)), &listing) != nil || len(listing.Items) != 1 {
		t.Fatal("listing")
	}
	if e := os.Symlink("docs/test", dir+"/link"); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"link", "..%2Ftest", "%2Fetc%2Fshadow", "docs%2F..", "%00", ".ax-upload", "a%5Cb", "%2E"} {
		request("POST", fmt.Sprintf("/remove?path=%s", p), "", true, true, 400)
	}
	d.busy <- true
	request("GET", "/list?path=.", "", true, false, 429)
	<-d.busy
	free = reserve
	request("POST", "/file?path=full", "foo", true, true, 413)
	request("POST", "/remove?path=docs", "", true, true, 409)
	free = 0 // a full but still mounted drive must permit freeing space
	request("POST", "/remove?path=docs/test", "", true, true, 204)
	request("POST", "/remove?path=docs", "", true, true, 204)
}
