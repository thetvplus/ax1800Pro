package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Called only from the private radio test root, with a stub ubus.
func testSteadyRadio(t *testing.T) {
	t.Setenv("NO_AP", "")
	t.Setenv("RADIOS", `{"values":{
		"radio0":{"band":"5g","disabled":"0","channel":"auto"},
		"radio1":{"band":"2g","disabled":"1"},
		"default_radio0":{"device":"radio0","mode":"sta","network":"wwan","ssid":"fixture","disabled":"1"},
		"default_radio1":{"device":"radio1","mode":"ap","network":"lan","ssid":"local","disabled":"1","encryption":"psk2","key":"test-only"},
		"ax_wired":{"device":"radio0","mode":"ap","network":"lan","ssid":"local","disabled":"0","encryption":"psk2","key":"test-only"},
		"wan":{"proto":"dhcp","auto":"1"},"wwan":{"proto":"dhcp","auto":"1"}
	}}`)
	now := time.Now()
	state := travelState{version: radioVersion(), count: 3, wired: true}
	var m channelMonitor
	tick := func() {
		state.tick(now, &m, wireSample{wired: true, known: true})
		now = now.Add(time.Minute)
	}
	for range 10 {
		tick()
	}
	calls, err := os.ReadFile("/calls")
	if err != nil {
		t.Fatal(err)
	}
	config, health := strings.Count(string(calls), "uci get"), strings.Count(string(calls), "get_status")
	t.Logf("10 stable minutes: %d config reads, %d AP checks", config, health)
	if config != 4 || health != 10 {
		t.Fatal("unexpected radio calls", string(calls))
	}
	// Renew the identifier, then lose the AP. The very next check must
	// rebuild the plan and ask netifd before considering a restart.
	tick()
	t.Setenv("NO_AP", "1")
	tick()
	calls, err = os.ReadFile("/calls")
	if err != nil || !strings.HasSuffix(string(calls), "uci get\nuci get\nhostapd.phy0-ap0 get_status\nnetwork.wireless status\n") || state.healthy != "" {
		t.Fatal("missing fresh configuration or fallback check", err, string(calls))
	}
	t.Setenv("NO_AP", "")
	tick()
	for _, pending := range []string{"/tmp/.uci/wireless", "/tmp/.uci/network", powerTrial} {
		if state.healthy == "" {
			t.Fatal("AP identifier missing before pending change")
		}
		if err := os.WriteFile(pending, []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
		tick()
		if state.healthy != "" {
			t.Fatal("cached AP survived pending change", pending)
		}
		if err := os.Remove(pending); err != nil {
			t.Fatal(err)
		}
		tick()
	}
	unknown := state
	unknown.tick(now, &m, wireSample{})
	if unknown.count != 0 || unknown.healthy != "" {
		t.Fatal("unknown carrier retained previous status")
	}
	if state.healthy == "" || state.ready(now, false, state.version) || state.healthy != "" {
		t.Fatal("cached AP survived uplink change")
	}
}

// The disposable root supplies ordinary files in place of sysfs and procfs.
func testWireSample(t *testing.T) {
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const routes = "/proc/net/route"
	const carrier = "/sys/class/net/wan/carrier"
	t.Cleanup(func() { write(routes, "") })
	write(routes, wanRoutes)
	write("/proc/net/arp", wanNeighbor)
	if got := sampleWire(); got != (wireSample{}) {
		t.Fatal("missing carrier must not promote or demote the AP")
	}
	write(carrier, "1\n")
	home := identifyWired(wanRoutes, wanNeighbor, "boot 6 1")
	if got := sampleWire(); got != (wireSample{link: home, wired: true, known: true}) || home.Token == "" {
		t.Fatal("identity mismatch")
	}
	version := radioVersion()
	if !radioUnchanged(version, true) {
		t.Fatal("stable WAN failed the pre-commit check")
	}
	write("/sys/class/net/wan/carrier_changes", "3\n")
	if got := sampleWire(); got.link.Token == home.Token || got.link.Profile != home.Profile {
		t.Fatal("reconnected cable reused the previous grant")
	}
	write("/proc/net/arp", "")
	if got := sampleWire(); got != (wireSample{wired: true, known: true}) {
		t.Fatal("missing neighbor must revoke trust without dropping the uplink")
	}
	write(carrier, "0\n")
	if got := sampleWire(); got != (wireSample{known: true}) || radioUnchanged(version, true) {
		t.Fatal("disconnected cable still reported up")
	}
	write(carrier, "1\n")
	write(routes, "")
	if got := sampleWire(); got != (wireSample{known: true}) {
		t.Fatal("carrier alone is not a route")
	}
}

func TestWatchInterval(t *testing.T) {
	for _, tc := range []struct{ now, last, seconds int64 }{
		{90, 0, 15}, {90, 100, 15}, {100, 100, 60}, {676, 100, 24}, {700, 100, 15},
	} {
		if got := watchInterval(tc.now, tc.last, 10); got != time.Duration(tc.seconds)*time.Second {
			t.Fatal(tc, got)
		}
	}
}

type testEventBody struct {
	io.Reader
	closed bool
}

func (r *testEventBody) Close() error { r.closed = true; return nil }

func TestBoundedWarnings(t *testing.T) {
	events := make(chan time.Time, 2)
	msg := func(i int) string { return fmt.Sprintf("{\"payload\":\"AX-OUT miss %016x\"}\n", i) }
	check := func(code int, data string, want int) {
		t.Helper()
		body := &testEventBody{Reader: strings.NewReader(data)}
		readFailures(&http.Response{StatusCode: code, Body: body}, events)
		if !body.closed || len(events) != want {
			t.Fatal("bad stream cleanup or unexpected trigger", body.closed, len(events))
		}
	}
	check(503, msg(1)+msg(2)+msg(3), 0)
	check(200, msg(1)+msg(2), 0)
	check(200, msg(3)+strings.Repeat(" ", 8192)+msg(1)+msg(2), 0)
	check(200, msg(1)+"bad\n"+msg(1)+msg(2)+strings.Repeat("x", 1<<20)+"\n"+msg(3), 1)
	check(200, strings.Repeat(msg(1)+msg(2)+msg(3), 10), 2)
}

func TestBoundedReads(t *testing.T) {
	p := t.TempDir() + "/value"
	for _, want := range []string{"", "1\n", strings.Repeat("x", 128)} {
		if err := os.WriteFile(p, []byte(want), 0600); err != nil {
			t.Fatal(err)
		}
		if value, ok := linkValue(p); ok != (want == "1\n") || ok && value != "1" {
			t.Fatal(value, ok)
		}
	}
	var out commandOutput
	if _, err := out.ReadFrom(strings.NewReader(strings.Repeat("x", outputLimit+2))); err == nil {
		t.Fatal("unbounded report")
	}
	var exact commandOutput
	if n, err := exact.Write(make([]byte, outputLimit)); n != outputLimit || err != nil {
		t.Fatal("valid response rejected at limit", n, err)
	}
	if n, err := exact.Write([]byte("x")); err == nil || n != 0 || exact.buf.Len() != outputLimit {
		t.Fatal("extra output accepted after limit", n, err)
	}
	if b, err := radioOutput("", "/bin/sh", "-c", "echo partial; exit 1"); err == nil || b != nil {
		t.Fatal("partial child output accepted")
	}
	if b, err := radioOutput("fixture", "/bin/cat"); err != nil || string(b) != "fixture" {
		t.Fatal("valid helper input lost", err)
	}
}

type interruptedBody struct{}

func (interruptedBody) Read([]byte) (int, error) { panic(http.ErrAbortHandler) }

func TestUploadPanicCleanup(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	d := &cloud{addr: driveAddr, root: root, auth: testDriveLogin(), busy: make(chan bool, 1),
		space: func() (uint64, bool) { return 2 * reserve, true }}
	r := httptest.NewRequest("POST", "https://"+driveAddr+"/file?path=data", interruptedBody{})
	r.SetBasicAuth("disk", "test-only")
	r.Header.Set("Origin", "https://"+driveAddr)
	r.Header.Set("X-AX-Drive", "1")
	r.ContentLength = 8
	func() {
		defer func() {
			if recover() != http.ErrAbortHandler {
				t.Fatal("test did not reach the upload reader")
			}
		}()
		d.ServeHTTP(httptest.NewRecorder(), r)
	}()
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 || len(d.busy) != 0 {
		t.Fatal("upload file or transfer slot leaked", files, err)
	}
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		target, _ := os.Readlink("/proc/self/fd/" + fd.Name())
		if strings.HasPrefix(target, dir+"/.ax-upload") {
			t.Fatal("staging file still open")
		}
	}
}

func TestDomainBlocks(t *testing.T) {
	const n = 9000
	set := newDomains(n)
	var src strings.Builder
	for i := n - 1; i >= 0; i-- {
		fmt.Fprintf(&src, "0.0.0.0 ADS%05d.example.org\n", i)
	}
	for range 2 {
		if err := set.read(strings.NewReader(src.String()), false); err != nil {
			t.Fatal(err)
		}
	}
	names := set.sorted()
	if len(names) != n || set.Duplicates != n || set.names != nil || set.slots != nil || set.block.Cap() != 0 {
		t.Fatal("bad deduplication or retained scratch storage")
	}
	for i, name := range names {
		if name != fmt.Sprintf("ads%05d.example.org", i) {
			t.Fatal("corrupt domain", i)
		}
	}
}

func linkFixture() string {
	return strings.Repeat("192.0.2.8 0x1 0x2 00:11:22:33:44:55 * br-lan\n", 16) + wanNeighbor
}

func BenchmarkLinkCheck(b *testing.B) {
	arp := linkFixture()
	b.ReportAllocs()
	for b.Loop() {
		if route := inspectWAN(wanRoutes); !route.present || route.identify(arp, "boot 6 1").Token == "" {
			b.Fatal("lost uplink")
		}
	}
}

func mountFixture() string {
	return strings.Repeat("6 1 0:5 / /proc rw - proc proc rw\n", 30) +
		"7 1 179:24 / /mnt/axdata rw,nosuid,nodev,noexec - ext4 /dev/mmcblk0p24 rw\n"
}

func BenchmarkMountCheck(b *testing.B) {
	table := mountFixture()
	b.ReportAllocs()
	for b.Loop() {
		if dataDevice(table) != dataBlock {
			b.Fatal("volume not identified")
		}
	}
}

func listenerFixture(b *testing.B) string {
	dir := b.TempDir()
	for _, proto := range []string{"tcp", "udp"} {
		state := "0A"
		if proto == "udp" {
			state = "07"
		}
		rows := "0: 0100007F:041D 00000000:0000 " + state + "\n1: 00000000:1ED7 00000000:0000 " + state + "\n" +
			strings.Repeat("2: 0100007F:9999 0100007F:041D 01\n", 512)
		if err := os.WriteFile(dir+"/"+proto, []byte(rows), 0600); err != nil {
			b.Fatal(err)
		}
	}
	return dir
}

func BenchmarkListenerCheck(b *testing.B) {
	dir := listenerFixture(b)
	b.ReportAllocs()
	for b.Loop() {
		if proxySockets(dir) != proxyAll {
			b.Fatal("missing listeners")
		}
	}
}

// Approximate the relative frequency of three parsers, without real
// network or device access. Compare GC counts only for a fixed -benchtime.
func BenchmarkControllerChecks(b *testing.B) {
	arp, table, dir := linkFixture(), mountFixture(), listenerFixture(b)
	var start, end runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&start)
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		if route := inspectWAN(wanRoutes); !route.present || route.identify(arp, "boot 6 1").Token == "" {
			b.Fatal("lost uplink")
		}
		if i%30 == 0 && (dataDevice(table) != dataBlock || proxySockets(dir) != proxyAll) {
			b.Fatal("invalid mount or listener")
		}
		i++
	}
	runtime.ReadMemStats(&end)
	b.ReportMetric(float64(end.NumGC-start.NumGC), "GCs")
}
