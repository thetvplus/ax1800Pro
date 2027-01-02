package main

import (
	"bufio"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
)

func TestRevisionCompatibility(t *testing.T) {
	dir := t.TempDir()
	paths := []string{dir, dir + "/missing", dir + "/present"}
	if err := os.WriteFile(paths[2], []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, list := range [][]string{nil, paths[1:2], paths, paths[1:]} {
		h := sha256.New()
		for i, path := range list {
			var st syscall.Stat_t
			if syscall.Stat(path, &st) == nil {
				fmt.Fprintf(h, "%d/%d/%d/%d/%d/%d;", i, st.Dev, st.Ino, st.Size, st.Mtim.Sec, st.Mtim.Nsec)
			}
		}
		if revisionOf(list...) != fmt.Sprintf("%x", h.Sum(nil)[:16]) {
			t.Fatal("revision format changed")
		}
	}
}

func BenchmarkRadioRevision(b *testing.B) {
	d := b.TempDir()
	paths := []string{d + "/network", d + "/wireless"}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("cfg"), 0600); err != nil {
			b.Fatal(err)
		}
	}
	want := revisionOf(paths...)
	b.ReportAllocs()
	for b.Loop() {
		if revisionOf(paths...) != want {
			b.Fatal("unstable revision")
		}
	}
}

// Build the same on-disk format as a published list, outside the timed loop.
func localTable(t testing.TB, count int) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(dir+"/active", 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(dir + "/active/block")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w, digest := bufio.NewWriter(f), sha256.New()
	fmt.Fprintf(w, "# AX %d %064d\n", count, 0)
	for i := range count {
		d := fmt.Sprintf("ad%06d.example.org\n", i)
		digest.Write([]byte(d))
		w.WriteString("0.0.0.0 ")
		w.WriteString(d)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(fmt.Appendf(nil, "# AX %d %x\n", count, digest.Sum(nil)), 0); err != nil {
		t.Fatal(err)
	}
	return dir
}

func BenchmarkPublishedMerge(b *testing.B) {
	for _, tc := range [][2]int{{512, 1}, {250000, 1}, {250000, 100000}, {499999, 1}, {799999, 1}} {
		n, add := tc[0], tc[1]
		b.Run(fmt.Sprintf("%d+%d", n, add), func(b *testing.B) {
			if n+add > capacity().Hosts {
				b.Skip("above device limit")
			}
			dir := localTable(b, n)
			var input strings.Builder
			input.WriteString("AD000001.example.org\n")
			for i := range add {
				fmt.Fprintf(&input, "new%06d.example.org\n", i)
			}
			b.ReportAllocs()
			for b.Loop() {
				names, st, err := readHosts(dir, true, strings.NewReader(input.String()))
				if err != nil || len(names) != n+add || st.Duplicates != 1 || st.Added != add {
					b.Fatal(st, err)
				}
			}
		})
	}
}

func TestBadBaseTail(t *testing.T) {
	dir := localTable(t, 5000)
	h := hostStatus(dir)
	if !intact(h) {
		t.Fatal("bad fixture")
	}
	f, err := os.OpenFile(h.Path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	// Keep a syntactically valid last name, but damage its checksum.
	_, err = f.WriteAt([]byte("x"), st.Size()-2)
	if f.Close() != nil || err != nil {
		t.Fatal("unable to corrupt fixture")
	}
	if names, _, err := readHosts(dir, true, strings.NewReader("new.example.org\n")); err == nil || names != nil {
		t.Fatal("corrupt table entered the merge")
	}
}

func TestSubscriptionDeadlines(t *testing.T) {
	const now = int64(1800000000)
	dir := t.TempDir()
	n, s := nodeStore{dir, dir}, feedStore{dir, dir, dir}
	var clock updateClock
	save := func(path string, v any) {
		t.Helper()
		if err := saveJSON(path, v); err != nil {
			t.Fatal(err)
		}
	}
	check := func(at int64, want string) {
		t.Helper()
		if got := clock.pending(at, n, s); got != want {
			t.Fatalf("at %d: got %q, want %q", at, got, want)
		}
	}
	check(now, "")
	save(n.file(), nodeSubscription{URL: listA})
	save(s.file(), feedPlan{Days: 1, Last: now - 86300, URLs: []string{listB}})
	check(now, "")
	check(now+99, "")
	check(now+100, "feeds")
	check(now, "")
	save(s.state(), attempt{Force: true, Version: revisionOf(s.file())})
	check(now+1, "feeds")
	save(dir+"/disabled", true)
	check(now+2, "")
	if err := os.Remove(dir + "/disabled"); err != nil {
		t.Fatal(err)
	}
	save(s.state(), attempt{Retry: now + 300, Version: revisionOf(s.file())})
	check(now+120, "")
	check(now+300, "feeds")
	save(n.file(), nodeSubscription{URL: listA, Days: 1})
	check(now+300, "nodes")
	check(1, "")
	save(n.state(), attempt{Retry: now + 400, Version: revisionOf(n.file())})
	check(now+300, "feeds")
	check(now+400, "nodes")
	save(n.file(), nodeSubscription{URL: listB})
	save(s.file(), feedPlan{Days: 1, Last: now, URLs: []string{listA}})
	check(now+400, "")
	if err := os.Remove(s.state()); err != nil {
		t.Fatal(err)
	}
	check(now+401, "")
	// Atomic replacement can retain both file length and mtime.
	before, err := os.Stat(s.file())
	if err != nil {
		t.Fatal(err)
	}
	save(s.file(), feedPlan{Days: 1, Last: now - 86400, URLs: []string{listA}})
	if err := os.Chtimes(s.file(), before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	check(now+402, "feeds")
}

func TestRefreshReads(t *testing.T) {
	const now = int64(1800000000)
	dir := t.TempDir()
	file := dir + "/plan"
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	var timer refreshTimer
	reads := 0
	deadline := func(attempt) (int64, error) {
		reads++
		if reads == 1 {
			return 0, io.ErrUnexpectedEOF
		}
		return now + 7200, nil
	}
	for _, delta := range []int64{0, 60, 120, 3600, 3660, -7200, 7200} {
		if refreshDue(&timer, now+delta, file, dir+"/state", deadline) != (delta == 7200) {
			t.Fatal(delta)
		}
	}
	if reads != 5 {
		t.Fatal("expected retry, hourly and clock change checks", reads)
	}
}

// Called only by TestIsolatedRadio in the disposable filesystem.
func testRuntimeStore(t *testing.T) {
	for _, dir := range []string{run, data} {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(dir, &fs); err != nil {
			t.Fatal(err)
		}
		tmp, err := stageFile(dir, 0600, func(w io.Writer) error {
			_, err := io.WriteString(w, "complete")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		path := dir + "/fixture"
		if tmp.inRAM != (dir == run && fs.Type == 0x01021994) || tmp.publish(path) != nil || tmp.name != "" {
			t.Fatal("invalid staging", dir)
		}
		tmp.discard()
		if err := replace(dir, path, 0600, func(io.Writer) error { return io.ErrShortWrite }); err == nil {
			t.Fatal("failed write accepted")
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != "complete" {
			t.Fatal("lost previous snapshot")
		}
	}
}

func BenchmarkIdleSubscriptions(b *testing.B) {
	const now = int64(1800000000)
	dir := b.TempDir()
	n, s := nodeStore{dir, dir}, feedStore{dir, dir, dir}
	var urls []string
	for i := range 8 {
		urls = append(urls, fmt.Sprintf("https://lists.example.org/%d", i))
	}
	if saveJSON(n.file(), nodeSubscription{URL: listA}) != nil ||
		saveJSON(s.file(), feedPlan{URLs: urls, Days: 1, Last: now}) != nil {
		b.Fatal("cannot create plans")
	}
	var clock updateClock
	b.ReportAllocs()
	for b.Loop() {
		if clock.pending(now+60, n, s) != "" {
			b.Fatal("unexpected update")
		}
	}
}
