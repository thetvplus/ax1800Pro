package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

const listA = "https://first.example.org/list?token=PRIVATE"
const listB = "https://second.example.org/hosts"

func TestSourceDetails(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{dir, dir + "/hosts", dir}
	if err := os.MkdirAll(s.hosts+"/active", 0755); err != nil {
		t.Fatal(err)
	}
	public := "https://cdn.jsdelivr.net/gh/example/rules@main/list.txt"
	if e := s.configureSources(1, []string{public, listA}, false, []bool{false, true}); e != nil {
		t.Fatal(e)
	}
	if s.info()["queued"] != true {
		t.Fatal("new feed should show as queued")
	}
	if e := s.refresh(func(u string) (io.ReadCloser, error) {
		if v := s.info(); v["busy"] != true || v["current"] != 1 || v["queued"] != false {
			t.Fatal("missing current feed")
		}
		if u != public {
			t.Fatal("disabled source downloaded")
		}
		return io.NopCloser(strings.NewReader("ads.example.org\nads.example.org\n")), nil
	}, func() error { return nil }); e != nil {
		t.Fatal(e)
	}
	p, e := s.read()
	if e != nil || p.Records[0].Updated == 0 || p.Records[0].Added != 1 || p.Counts[0] != 2 || p.Records[0].Bytes != 32 || p.Records[1].Updated != 0 {
		t.Fatal("incorrect source stats", e, p.Records)
	}
	out, e := s.links(nil)
	if e != nil || out["links"].([]string)[0] != public || out["links"].([]string)[1] != "" || strings.Contains(string(marshal(s.info())), "list.txt") {
		t.Fatal("URL visibility")
	}
	index := 1
	if one, e := s.links(&index); e != nil || one["link"] != listA {
		t.Fatal("explicit link")
	}
	index = 2
	if _, e := s.links(&index); e == nil {
		t.Fatal("invalid index")
	}
	if s.configureSources(1, p.URLs, false, []bool{true, true}) == nil {
		t.Fatal("all disabled")
	}
	if s.configureSources(1, p.URLs, false, []bool{false, false}) != nil {
		t.Fatal("enable")
	}
	e = s.refresh(func(u string) (io.ReadCloser, error) {
		if u == listA {
			return nil, &downloadProblem{"HTTP 404"}
		}
		return io.NopCloser(strings.NewReader("changed.example.org\n")), nil
	}, func() error { return nil })
	p, readErr := s.read()
	if e != nil || readErr != nil || len(p.Records) != 2 || !strings.Contains(p.Records[1].Problem, "404") || p.Counts[1] != 0 {
		t.Fatal("report the new broken source and publish the working source")
	}
	if info := s.info(); info["failed"] != 1 || info["failedIndex"] != 2 || info["partial"] != true {
		t.Fatal("partial failure not reported")
	}
	if exists(s.progress()) || s.info()["queued"] != false {
		t.Fatal("stale progress after failed batch")
	}
	if b, _ := os.ReadFile(hostStatus(s.hosts).Path); !strings.Contains(string(b), "changed.example.org") {
		t.Fatal("new source blocked refresh")
	}
}

func TestPasteExistingFeed(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{dir, dir + "/hosts", dir}
	if e := s.configureSources(1, []string{listA, listB}, false, []bool{true, false}); e != nil {
		t.Fatal(e)
	}
	edit := feedEdit{Days: 1, Retain: []int{0, 1}, URLs: []string{listA, "https://third.example.org/hosts", listB},
		Disabled: []bool{true, false, false, false, false}, Deduplicate: true}
	if e := s.edit(request{Revision: revisionOf(s.file())}, strings.NewReader(string(marshal(edit)))); e != nil {
		t.Fatal(e)
	}
	p, err := s.read()
	if err != nil || len(p.URLs) != 3 || !p.disabled(0) || p.disabled(1) || p.disabled(2) || p.URLs[2] != edit.URLs[1] {
		t.Fatal("paste changed saved status or failed to deduplicate")
	}
}

func TestFeedIdentity(t *testing.T) {
	for _, pair := range [][2]string{
		{listA, "HTTPS://FIRST.EXAMPLE.ORG:443/list?token=PRIVATE"},
		{"https://example.org", "https://EXAMPLE.org:443/"},
		{"https://example.org?x", "https://example.org/?x"},
	} {
		if feedKey(pair[0]) != feedKey(pair[1]) {
			t.Fatal("missed equivalent URLs")
		}
	}
	seen := map[string]bool{}
	for _, tail := range []string{"/a", "/A", "/a/", "/a%2Fb", "/a/b", "/a?x=A", "/a?x=a", "/a?", ":444/a", "/b/../a"} {
		key := feedKey("https://example.org" + tail)
		if seen[key] {
			t.Fatal("merged different request targets", tail)
		}
		seen[key] = true
	}
	dir := t.TempDir()
	s := feedStore{dir, dir + "/hosts", dir}
	if err := s.configureSources(1, []string{listA, listB}, false, []bool{true, false}); err != nil {
		t.Fatal(err)
	}
	version := revisionOf(s.file())
	save := func(edit feedEdit) error {
		return s.edit(request{Revision: version}, strings.NewReader(string(marshal(edit))))
	}
	equiv := "https://FIRST.example.org:443/list?token=PRIVATE"
	e := feedEdit{Days: 1, Retain: []int{0, 1}, URLs: []string{equiv}, Disabled: []bool{true, false, false}, Deduplicate: true}
	if err := save(e); err != nil || revisionOf(s.file()) != version {
		t.Fatal("duplicate rewrote a private or paused feed", err)
	}
	e.Retain, e.Disabled, e.Replaced = []int{0}, []bool{false, false}, 1
	if err := save(e); err == nil || revisionOf(s.file()) != version || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("replacement collision lost a row or leaked a token")
	}
	e.URLs = []string{"http://first.example.org/list?token=PRIVATE"}
	e.Replaced = 0
	if err := save(e); err == nil {
		t.Fatal("invalid link skipped as a duplicate")
	}
	if err := s.configureSources(1, []string{listA, equiv}, false, nil); err == nil {
		t.Fatal("replace-all allowed an equivalent URL")
	}
}

func TestUpdateIntervals(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for d := 0; d <= 15; d++ {
		p := feedPlan{URLs: []string{listA}, Days: d, Last: now.Unix()}
		if p.valid() != (d > 0 && d <= 14) {
			t.Fatal(d)
		}
		if !p.valid() {
			continue
		}
		due := now.Add(time.Duration(d) * 24 * time.Hour).Unix()
		if p.next(attempt{}) != due || p.next(attempt{Retry: due + 123}) != due+123 || p.next(attempt{Force: true}) != 0 {
			t.Fatal("bad deadline", d)
		}
	}
	for _, urls := range [][]string{nil, {listA, listA}, {"http://example.org"}, {"https://127.0.0.1"}, {"https://user:pass@test.org/key"}, {listA + "#fragment"}} {
		if (feedPlan{Days: 1, URLs: urls}).valid() {
			t.Fatal("bad list accepted")
		}
	}
}

func TestFeedLifecycle(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{data: dir, hosts: dir + "/hosts", run: dir}
	now := time.Now().Unix()
	reloads := 0
	reload := func() error { reloads++; return nil }
	if _, e := changeHosts(s.hosts, "replace", strings.NewReader("keep.example.org\n"), reload); e != nil {
		t.Fatal(e)
	}
	if err := s.configureSources(1, []string{listA, listB}, true, nil); err != nil {
		t.Fatal(err)
	}
	a := "0.0.0.0 stale.example.org\nkeep.example.org\nshared.example.org\n"
	b := "shared.example.org\nads.second.example.org\n"
	calls := 0
	fetcher := func(u string) (io.ReadCloser, error) {
		calls++
		if u == listA {
			return io.NopCloser(strings.NewReader(a)), nil
		}
		return io.NopCloser(strings.NewReader(b)), nil
	}
	run := func() {
		t.Helper()
		if err := s.refresh(fetcher, reload); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if reloads != 2 || hostStatus(s.hosts).Count != 4 || s.due(now+3600) || !s.due(now+86500) {
		t.Fatal("initial merge or schedule")
	}
	if strings.Contains(string(marshal(s.info())), "PRIVATE") {
		t.Fatal("URL leaked")
	}
	if f, err := os.Stat(s.file()); err != nil || f.Mode().Perm() != 0600 {
		t.Fatal("plan permissions")
	}
	run()
	if calls != 2 {
		t.Fatal("early request")
	}
	force := func() {
		t.Helper()
		if err := s.queue(); err != nil {
			t.Fatal(err)
		}
	}
	force()
	run()
	if reloads != 2 {
		t.Fatal("identical data reloaded DNS")
	}
	original, _ := os.Stat(hostStatus(s.hosts).Path)
	a = "new.example.org\n"
	for _, bad := range []string{"", "<html>\nmalicious.example.org\n</html>", "||ad.example.org^", strings.Repeat("x", 70000), "second.example.org\n", "First.example.org.\n"} {
		b = bad
		force()
		if err := s.refresh(fetcher, reload); err == nil || s.due(now+60) {
			t.Fatal("did not back off after invalid source")
		}
		after, _ := os.Stat(hostStatus(s.hosts).Path)
		if !os.SameFile(original, after) || reloads != 2 {
			t.Fatal("partial list published")
		}
	}
	b = "ads.second.example.org\n"
	force()
	run()
	result, _ := os.ReadFile(hostStatus(s.hosts).Path)
	if reloads != 3 || !strings.Contains(string(result), "keep.example.org") || strings.Contains(string(result), "stale.example.org") || hostStatus(s.hosts).Count != 3 {
		t.Fatal("wrong reconciliation")
	}
	if err := s.configureSources(14, nil, false, nil); err != nil || s.due(now+86401) {
		t.Fatal("changing interval discarded subscription")
	}
	force()
	if _, err := changeHosts(s.hosts, "hosts-off", nil, reload); err != nil {
		t.Fatal(err)
	}
	prev := calls
	run()
	if prev != calls || hostStatus(s.hosts).Enabled {
		t.Fatal("paused filtering was restarted")
	}
	if err := s.stop(); err != nil || exists(s.file()) || hostStatus(s.hosts).Count != 3 {
		t.Fatal("stop lost snapshot")
	}
}
func TestFeedAborts(t *testing.T) {
	for _, scenario := range []string{"network", "shrunk", "superseded", "paused", "busy", "dns"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			s := feedStore{data: dir, hosts: dir + "/hosts", run: dir}
			reload := func() error { return nil }
			if _, e := changeHosts(s.hosts, "replace", strings.NewReader("old.example.org\n"), reload); e != nil {
				t.Fatal(e)
			}
			p := feedPlan{Days: 1, URLs: []string{listA}, Counts: []int{1500}}
			if scenario != "shrunk" {
				p.Counts = nil
			}
			if err := saveJSON(s.file(), p); err != nil {
				t.Fatal(err)
			}
			fetcher := func(u string) (io.ReadCloser, error) {
				switch scenario {
				case "network":
					return nil, fmt.Errorf("download %s", u)
				case "superseded":
					if e := s.stop(); e != nil {
						t.Fatal(e)
					}
				case "paused":
					if _, e := changeHosts(s.hosts, "hosts-off", nil, reload); e != nil {
						t.Fatal(e)
					}
				case "busy":
					lock, e := tryLock(dir + "/lock")
					if e != nil {
						t.Fatal(e)
					}
					t.Cleanup(func() { lock.Close() })
				}
				return io.NopCloser(strings.NewReader("replaced.example.org\n")), nil
			}
			if scenario == "dns" {
				reload = func() error { return errors.New("no dns") }
			}
			err := s.refresh(fetcher, reload)
			if scenario != "superseded" && scenario != "paused" && err == nil {
				t.Fatal("expected failure")
			}
			old, _ := os.ReadFile(hostStatus(s.hosts).Path)
			if !strings.Contains(string(old), "old.example.org") || (scenario == "paused" && hostStatus(s.hosts).Enabled) {
				t.Fatal("did not preserve table")
			}
			status, _ := json.Marshal(s.info())
			if strings.Contains(string(status), "PRIVATE") {
				t.Fatal("URL leaked during failure")
			}
		})
	}
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestFeedInterruptedAndNoOp(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{data: dir, hosts: dir + "/hosts", run: dir}
	if err := os.MkdirAll(s.hosts+"/active", 0755); err != nil {
		t.Fatal(err)
	}
	if err := s.configureSources(1, []string{listA}, false, nil); err != nil {
		t.Fatal(err)
	}
	stamp := revisionOf(s.file())
	if err := s.configureSources(1, nil, false, nil); err != nil || stamp != revisionOf(s.file()) {
		t.Error("unchanged plan should not be rewritten")
	}
	failed := func(string) (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(strings.NewReader("valid.example.org\n"), brokenBody{})), nil
	}
	if err := s.refresh(failed, func() error { t.Fatal("partial output reached DNS"); return nil }); err == nil || exists(s.hosts+"/active/block") {
		t.Fatal("accepted interrupted input")
	}
	if err := s.configureSources(1, nil, false, nil); err != nil || s.due(time.Now().Unix()) {
		t.Fatal("duplicate save erased failure backoff")
	}
	if err := s.configureSources(1, []string{listB}, false, nil); err != nil || !s.due(time.Now().Unix()) {
		t.Fatal("replacing a failed source did not reschedule")
	}
}

func TestRevisionAndContention(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/profile"
	if err := save(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	old := revisionOf(path)
	if err := save(path, []byte("two")); err != nil || revisionOf(path) == old {
		t.Fatal("stale same-size replacement undetected")
	}
	f, e := tryLock(dir + "/lock")
	if e != nil {
		t.Fatal(e)
	}
	if !locked(dir + "/lock") {
		t.Fatal("lost lock")
	}
	f.Close()
	if locked(dir + "/lock") {
		t.Fatal("lock retained")
	}
}

func TestEditFeedSources(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{data: dir, hosts: dir + "/hosts", run: dir}
	old := feedPlan{URLs: []string{listA, listB}, Days: 1, Last: 100, Counts: []int{4000, 3000}}
	if err := saveJSON(s.file(), old); err != nil {
		t.Fatal(err)
	}
	stamp := revisionOf(s.file())
	edit := func(revision string, retain []int, urls ...string) error {
		b := marshal(feedEdit{Days: 14, Retain: retain, URLs: urls})
		return s.edit(request{Revision: revision}, strings.NewReader(string(b)))
	}
	if edit("", []int{0}) == nil || edit(stamp, []int{-1}) == nil || edit(stamp, []int{2}) == nil ||
		edit(stamp, []int{1, 1}) == nil || edit(stamp, []int{}) == nil || edit(stamp, []int{0}, listA) == nil || revisionOf(s.file()) != stamp {
		t.Fatal("invalid edit accepted")
	}
	if err := edit(stamp, []int{1}, "https://new.example.org"); err != nil {
		t.Fatal(err)
	}
	p, err := s.read()
	if err != nil || p.Last != 0 || p.Days != 14 || len(p.URLs) != 2 || p.URLs[0] != listB || p.Counts[0] != 3000 || p.Counts[1] != 0 {
		t.Fatal("retained source lost its shrink protection")
	}
	stamp = revisionOf(s.file())
	calls := 0
	_, _, err = s.collect(p, func(string) (io.ReadCloser, error) {
		calls++
		if e := s.stop(); e != nil {
			t.Fatal(e)
		}
		return io.NopCloser(strings.NewReader(strings.Repeat("ads.example.org\n", 3000))), nil
	}, stamp)
	if !errors.Is(err, errSuperseded) || calls != 1 {
		t.Fatal("continued a cancelled batch", calls, err)
	}
}

func TestFeedByteBudget(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{data: dir, hosts: dir, run: dir}
	p := feedPlan{Days: 1, URLs: []string{listA, listB}}
	block := strings.Repeat("#"+strings.Repeat("x", 1022)+"\n", 1024)
	fetcher := func(raw string) (io.ReadCloser, error) {
		var parts []io.Reader
		if raw == listA || raw == listB {
			for range 31 {
				parts = append(parts, strings.NewReader(block))
			}
			// Both streams are exactly 32 MiB, including one valid line.
			parts = append(parts, strings.NewReader("a.example.org\n"+block[len("a.example.org\n"):]))
		} else {
			parts = append(parts, strings.NewReader("b.example.org\n"))
		}
		return io.NopCloser(io.MultiReader(parts...)), nil
	}
	stamp := revisionOf(s.file())
	set, _, err := s.collect(p, fetcher, stamp)
	if err != nil || set.Duplicates != 1 {
		t.Fatal("64 MiB boundary", err)
	}
	p.URLs = append(p.URLs, "https://third.example.org")
	if _, _, err = s.collect(p, fetcher, stamp); err == nil {
		t.Fatal("accepted oversize batch")
	}
}

func TestFeedCapacity(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{data: dir, hosts: dir + "/hosts", run: dir}
	if err := os.MkdirAll(s.hosts+"/active", 0755); err != nil {
		t.Fatal(err)
	}
	var urls []string
	for i := range 64 {
		urls = append(urls, fmt.Sprintf("https://src%d.example.com/list?token=PRIVATE", i))
	}
	if err := s.configureSources(1, urls, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.configureSources(1, append(urls, listA), false, nil); err == nil {
		t.Fatal("accepted 65 sources")
	}
	if err := s.configureSources(1, append(urls[:63], urls[0]), false, nil); err == nil {
		t.Fatal("duplicate")
	}
	ids := make([]int, len(urls))
	for i := range ids {
		ids[i] = i
	}
	version := revisionOf(s.file())
	duplicate := feedEdit{Days: 1, Retain: ids, URLs: urls, Deduplicate: true}
	if err := s.edit(request{Revision: version}, strings.NewReader(string(marshal(duplicate)))); err != nil || revisionOf(s.file()) != version {
		t.Fatal("duplicates were counted against the limit", err)
	}
	calls, reloads := 0, 0
	downloader := func(u string) (io.ReadCloser, error) {
		calls++
		return io.NopCloser(strings.NewReader(fmt.Sprintf("ads%d.example.org\nshared.example.org\n", calls))), nil
	}
	if err := s.refresh(downloader, func() error { reloads++; return nil }); err != nil {
		t.Fatal(err)
	}
	if calls != 64 || reloads != 1 || hostStatus(s.hosts).Count != 65 {
		t.Fatal(calls, reloads, hostStatus(s.hosts))
	}
	if strings.Contains(string(marshal(s.info())), "PRIVATE") {
		t.Fatal("secret in status")
	}
	if err := s.queue(); err != nil {
		t.Fatal(err)
	}
	calls = 0
	if err := s.refresh(func(u string) (io.ReadCloser, error) {
		if calls == 63 {
			return nil, errors.New("last source down")
		}
		return downloader(u)
	}, func() error { t.Error("incomplete refresh"); return nil }); err == nil || hostStatus(s.hosts).Count != 65 {
		t.Fatal("partial publication")
	}
}

func TestMissingFeedSchedule(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{dir, dir + "/hosts", dir}
	if err := os.MkdirAll(s.hosts+"/active", 0755); err != nil {
		t.Fatal(err)
	}
	if err := s.configureSources(3, []string{listA, listB}, false, nil); err != nil {
		t.Fatal(err)
	}
	err := s.refresh(func(string) (io.ReadCloser, error) {
		return nil, &downloadProblem{"下载失败，HTTP 404"}
	}, func() error { t.Fatal("unexpected reload"); return nil })
	a := s.attempt()
	p, readErr := s.read()
	if err == nil || readErr != nil || a.At == 0 || len(a.Issues) != 2 {
		t.Fatal("missing batch failure", err, readErr)
	}
	due := a.At + 3*86400
	if s.due(due-1) || !s.due(due) || s.info()["next"] != due {
		t.Fatal("missing files retried before the configured interval")
	}
	a.Force = true
	if p.next(a) != 0 {
		t.Fatal("manual update delayed")
	}
	a.Force = false
	for _, problem := range []string{"", "下载失败，HTTP 504", "超时"} {
		a.Issues[1] = problem
		if p.next(a) != a.Retry {
			t.Fatal("untried or transient failure delayed")
		}
	}
	p.Disabled[1] = true
	if p.next(a) != due {
		t.Fatal("disabled source affected retry")
	}
	if err := s.configureSources(3, []string{listA}, false, nil); err != nil || !s.due(a.At) {
		t.Fatal("editing a source should clear the retry", err)
	}
}

func TestImportAlongsideFeeds(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{dir, dir + "/hosts", dir}
	if err := os.MkdirAll(s.hosts+"/active", 0755); err != nil {
		t.Fatal(err)
	}
	if e := s.configureSources(1, []string{listA}, false, nil); e != nil {
		t.Fatal(e)
	}
	if e := saveJSON(s.state(), attempt{Version: revisionOf(s.file()), At: time.Now().Unix(), Retry: time.Now().Unix() + 4000}); e != nil {
		t.Fatal(e)
	}
	noop := func() error { return nil }
	first := importData{names: []string{"old.example.org"}}
	second := importData{names: []string{"new.example.org"}}
	for i, d := range []importData{first, first, second} {
		version := revisionOf(s.file(), s.state(), s.base(), s.base()+".alt")
		if _, e := s.installImport(d, noop); e != nil {
			t.Fatal(e)
		}
		if i == 1 && version != revisionOf(s.file(), s.state(), s.base(), s.base()+".alt") {
			t.Fatal("identical import rewrote a pinned table or its schedule")
		}
		p, e := s.read()
		if e != nil || p.Base == "" || !intact(readHeader(s.pinned(p))) || s.due(time.Now().Unix()) || p.URLs[0] != listA {
			t.Fatal("invalid base or retry lost", e)
		}
	}
	before := hostStatus(s.hosts)
	// A matching digest in the plan alone must not hide a missing base.
	plan, _ := s.read()
	if err := os.Remove(s.pinned(plan)); err != nil {
		t.Fatal(err)
	}
	if _, e := s.installImport(second, func() error { t.Fatal("unnecessary reload"); return nil }); e != nil {
		t.Fatal(e)
	}
	plan, _ = s.read()
	if h := readHeader(s.pinned(plan)); h.Sum != before.Sum || !intact(h) {
		t.Fatal("missing pinned table not repaired")
	}
	n := 0
	if _, e := s.installImport(first, func() error {
		n++
		if n == 1 {
			return diskErr
		}
		return nil
	}); e == nil || n != 2 || before.Sum != hostStatus(s.hosts).Sum {
		t.Fatal("failed reload changed rules", e)
	}
	if e := s.queue(); e != nil {
		t.Fatal(e)
	}
	if e := s.refresh(func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("added.example.org\nnew.example.org\n")), nil
	}, noop); e != nil {
		t.Fatal(e)
	}
	h := hostStatus(s.hosts)
	b, err := os.ReadFile(h.Path)
	if err != nil || h.Count != 2 || !strings.Contains(string(b), "new.example.org") || strings.Contains(string(b), "old.example.org") {
		t.Fatal("wrong local base", err)
	}
	if e := s.stop(); e != nil || exists(s.base()) || exists(s.base()+".alt") || !intact(h) {
		t.Fatal("subscription removal left a base or lost current table", e)
	}
}

func TestCheckHostsFormat(t *testing.T) {
	r := request{Op: "hosts-check"}
	d, e := r.readImport(strings.NewReader("demo.example.org\n0.0.0.0 Demo.example.org\n"))
	if e != nil || d.stats.Total != 1 || d.stats.Duplicates != 1 || d.names != nil {
		t.Fatal(e, d.stats)
	}
	for _, v := range []string{"[/example.org/]tls://resolver.example.org\nother.example.org", "||example.org^", "<html>"} {
		if _, e = r.readImport(strings.NewReader(v)); e == nil {
			t.Fatal("accepted unsupported format")
		}
	}
}

func TestFeedProtection(t *testing.T) {
	p := feedPlan{URLs: []string{listA, listB}, Disabled: []bool{false, true}}
	names := []string{"first.example.org", "second.example.org"}
	if err := p.protectSources(names, nil); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("source blocked or token leaked")
	}
	if err := p.protectSources(names, overrides{"first.example.org": false}); err != nil {
		t.Fatal("explicit allow or inactive feed ignored", err)
	}
	if err := p.protectSources(nil, overrides{"first.example.org": true}); err == nil {
		t.Fatal("custom rule stranded a feed")
	}
	if classifyDownload(fmt.Errorf("private: %w", errBlockedDNS)) != errBlockedDNS {
		t.Fatal("DNS block not distinguished from an unreachable server")
	}
}

func TestFeedFailureSummary(t *testing.T) {
	dir := t.TempDir()
	s := feedStore{dir, dir + "/hosts", dir}
	p := feedPlan{Days: 1, URLs: []string{listA, listB, "https://third.example.org/rules"}, Last: 1, Disabled: []bool{false, false, true},
		Records: []feedRecord{{}, {Problem: "404"}, {Problem: "disabled"}}}
	if err := saveJSON(s.file(), p); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		failed, index int
		partial       bool
		problem       string
		issues        []string
	}{
		{1, 2, true, "", nil},
		{2, 1, false, "源 1 下载失败", []string{"404", "404", "404"}},
		{1, 1, false, "源 1 下载中断", nil},
		{0, 0, false, "配置锁被占用", nil},
	} {
		if err := saveJSON(s.state(), attempt{Version: revisionOf(s.file()), Problem: tc.problem, Issues: tc.issues}); err != nil {
			t.Fatal(err)
		}
		v := s.info()
		if v["failed"] != tc.failed || v["failedIndex"] != tc.index || v["partial"] != tc.partial {
			t.Fatal("incorrect source summary", tc)
		}
	}
}
