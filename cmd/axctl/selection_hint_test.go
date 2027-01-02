package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAutoPoolIdentity(t *testing.T) {
	poolID := func(path, target string) string { id, _ := readPool(path, target); return id }
	p := sampleProfile(t)
	p.Plan = testPool(2)
	file := filepath.Join(t.TempDir(), "config.yaml")
	id := func() string {
		t.Helper()
		if err := saveJSON(file, config(p)); err != nil {
			t.Fatal(err)
		}
		return poolID(file, p.Plan.Target)
	}
	first := id()
	if len(first) != 32 || first == poolID(file, "gstatic") {
		t.Fatal("wrong identity")
	}
	p.Nodes[0], p.Nodes[1] = p.Nodes[1], p.Nodes[0]
	p.Plan.Order = []int{1, 0}
	p.Selected = 1
	if id() != first {
		t.Fatal("stable AX aliases lost on subscription reorder")
	}
	p.Nodes[1]["server"] = "new.example.com"
	if id() == first {
		t.Fatal("changed endpoint reused a nomination")
	}
	if err := save(file, []byte("broken")); err != nil || poolID(file, "cloudflare") != "" {
		t.Fatal("invalid config")
	}
}

func TestReadEntryGroups(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte(`{"proxies":[{"server":"EDGE.example.","port":443},{"server":"another.example","port":80},{"server":"edge.example","port":8443}]}`)
	if err := save(path, data); err != nil {
		t.Fatal(err)
	}
	id, entries := readPool(path, "cloudflare")
	if len(id) != 32 || !slices.Equal(entries, []uint16{0, 1, 0}) {
		t.Fatal("port groups", entries)
	}
	b, _ := json.Marshal(sample{Pool: id, Entries: entries})
	if bytes.Contains(b, []byte("example")) {
		t.Fatal("server saved")
	}
	if err := save(path, []byte(`{"proxies":[{}]}`)); err != nil {
		t.Fatal(err)
	}
	if _, entries := readPool(path, "cloudflare"); entries != nil {
		t.Fatal("missing host grouped")
	}
}

func TestAutoResume(t *testing.T) {
	const now, winner = 1800000000, 57
	p := testPool(69)
	path := filepath.Join(t.TempDir(), "exit-hint.json")
	s := sample{Pool: strings.Repeat("a", 32)}
	slow := func(i int) int { return 100 + i }
	for k := range 2 {
		last := s
		s = p.autoSelect(winner, s, now+int64(k)*3600, false, func(i int) int {
			if i == winner {
				return 55
			}
			return 350
		})
		s.When, s.Target, s.Reason = now+int64(k)*3600, p.Target, "private"
		s.remember(path, last, hintClock{})
		if k == 0 {
			first := readExitHint(path)
			if first.At != now || first.Slot != 0 || !first.seen(winner) {
				t.Fatal("first round should persist coverage without trusting a single winner")
			}
		}
	}
	raw, err := os.ReadFile(path)
	info, statErr := os.Stat(path)
	if err != nil || statErr != nil || info.Mode().Perm() != 0600 || len(raw) > 180 {
		t.Fatal("invalid checkpoint", err, statErr, len(raw))
	}
	for _, token := range []string{"cloudflare", "private", "Delay", "History", "server", "://"} {
		if bytes.Contains(raw, []byte(token)) {
			t.Fatal("unexpected persistent data", token)
		}
	}
	h := readExitHint(path)
	if h.Slot != winner+1 || h.At != s.When {
		t.Fatal("lost winner")
	}
	boot := sample{Pool: s.Pool}
	boot.restore(h, 69, now+4000)
	for i, q := range boot.History {
		if q.At != 0 && q != (quality{At: 1}) || (q.At != 0) != (s.History[i].At != 0) {
			t.Fatal("imported stale quality or missed a visited slot", i)
		}
	}
	for _, tc := range []struct{ current, active, saved, want int }{
		{0, 350, 90, 0}, {0, 0, 90, winner}, {0, 180, 0, 0}, {0, 120, 500, 0},
		{0, 0, 0, -1}, {winner, 120, 120, winner},
	} {
		got := p.autoSelect(tc.current, boot, now+4000, false, func(i int) int {
			switch i {
			case tc.current:
				return tc.active
			case winner:
				return tc.saved
			}
			return 0
		})
		if !slices.Contains(got.Slots, winner) || len(got.Slots) != 5 || got.Choice != tc.want || got.resume != 0 {
			t.Fatalf("%+v: %v", tc, got.checkResult)
		}
		seen := s.Covered
		for j, i := range got.Slots {
			if slices.Contains(got.Slots[:j], i) || (i != winner && i != tc.current && h.seen(i)) {
				t.Fatal("repeated a covered slot instead of exploring")
			}
			if !h.seen(i) {
				seen++
			}
		}
		if got.Covered != seen || got.Pool != s.Pool {
			t.Fatal("coverage did not resume")
		}
	}
	// The nomination consumes no extra probes and can't starve unseen slots.
	for k := range 18 {
		boot = p.autoSelect(0, boot, now+4000+int64(k)*1800, false, slow)
	}
	if boot.Covered != 69 {
		t.Fatal("incomplete coverage")
	}
}

func TestAutoHintWriteBudget(t *testing.T) {
	const start = 1800000000
	path := filepath.Join(t.TempDir(), "hint")
	s := sample{Pool: strings.Repeat("b", 32), History: make([]quality, maxNodes)}
	for i := range s.History {
		s.History[i] = quality{At: start, Good: 2}
	}
	// Extreme case: a different valid winner every five minutes, even after
	// a restart. Re-read the on-disk timestamp on every attempted write.
	for i := range 24 * 12 {
		s.When, s.Choice = start+int64(i)*300, i
		s.writeHint(path, hintClock{}, true)
		h := readExitHint(path)
		if h.At != start+int64(i*300/writeGap)*writeGap || h.Slot != (i*300/writeGap)*(writeGap/300)+1 {
			t.Fatal("flash throttle failed", i, h)
		}
	}
	h := readExitHint(path)
	s.Choice = h.Slot - 1
	for _, elapsed := range []int64{writeGap, refreshAfter - 1, refreshAfter} {
		s.When = h.At + elapsed
		s.writeHint(path, hintClock{}, true)
		if (readExitHint(path).At == h.At) != (elapsed < refreshAfter) {
			t.Fatal("unchanged state refresh", elapsed)
		}
	}
	if b, err := os.ReadFile(path); err != nil || len(b) > 200 {
		t.Fatal("oversized file", len(b), err)
	}
}

func TestCarryAcrossShortSessions(t *testing.T) {
	// A traveller turns the router off after the first round every time.
	const start, n = 1800000000, 69
	path := filepath.Join(t.TempDir(), "hint")
	p := testPool(n)
	pool := strings.Repeat("a", 32)
	prev, writes, maxDaily := 0, 0, 0
	for k := range 96 {
		now := int64(start + k*3600)
		before := readExitHint(path)
		boot := sample{Pool: pool}
		boot.restore(before, n, now)
		result := p.autoSelect(0, boot, now, false, func(i int) int { return 100 + i })
		result.When = now
		want := min(n, prev+4)
		if k == 0 {
			want = 5
		}
		if result.Covered != want {
			t.Fatalf("boot %d: coverage %d after %d", k, result.Covered, prev)
		}
		result.remember(path, boot, hintClock{})
		h := readExitHint(path)
		if h.Slot != 0 || h.At == 0 {
			t.Fatal("one round per boot should only save coverage", k)
		}
		if k%24 == 0 {
			writes = 0
		}
		if h.At != before.At {
			writes++
			prev = result.Covered
		}
		maxDaily = max(maxDaily, writes)
	}
	if prev != n || maxDaily > 7 {
		t.Fatalf("coverage %d/%d, peak writes/day %d", prev, n, maxDaily)
	}
	t.Logf("covered %d/%d, peak writes/day %d", prev, n, maxDaily)
}

func TestCheckpointDespiteWinnerChange(t *testing.T) {
	const start, n = 1800000000, 69
	path := filepath.Join(t.TempDir(), "hint")
	s := sample{Pool: strings.Repeat("a", 32), History: make([]quality, n)}
	for i := range s.History {
		s.History[i] = quality{At: start, Good: 1}
	}
	s.When, s.Choice = start, 4
	small := s
	small.History = slices.Clone(s.History)
	clear(small.History[21:])
	small.remember(path, small, hintClock{})
	s.Choice = 7
	s.When = start + 3599
	s.remember(path, small, hintClock{})
	if readExitHint(path).At != start {
		t.Fatal("early overwrite")
	}
	s.When++
	s.remember(path, small, hintClock{})
	h := readExitHint(path)
	if h.At != s.When || h.Slot != 5 {
		t.Fatalf("lost completed sweep or replaced proven nominee: %+v", h)
	}
	for i := range n {
		if !h.seen(i) {
			t.Fatal("missing tested slot", i)
		}
	}
	noExit := s
	noExit.Choice, noExit.When = -1, s.When+86400
	noExit.remember(path, s, hintClock{})
	if readExitHint(path).At != s.When {
		t.Fatal("failed round replaced usable hint")
	}
}

func TestProgressBudgetAndClock(t *testing.T) {
	const now = 1800000000
	path := filepath.Join(t.TempDir(), "hint")
	clock := hintClock{synced: true, deadline: path + ".uptime", up: 120}
	s := sample{Pool: strings.Repeat("c", 32), History: make([]quality, 69)}
	s.When = now
	s.History[0] = quality{At: now, Good: 1}
	s.remember(path, sample{}, clock)
	// Different winner, old slot no longer in RAM. A forward clock jump
	// cannot speed up writes. Old coverage must survive the eventual merge.
	s.History[0] = quality{}
	s.History[6] = quality{At: now + 86400, Good: 1}
	s.When, s.Choice = now+86400, 6
	clock.up += 4*3600 - 1
	s.remember(path, sample{}, clock)
	if h := readExitHint(path); h.At != now || !h.seen(0) || h.seen(6) {
		t.Fatal("clock jump bypassed progress limit")
	}
	clock.up++
	s.remember(path, sample{}, clock)
	h := readExitHint(path)
	if h.At != s.When || h.Slot != 0 || !h.seen(0) || !h.seen(6) {
		t.Fatal("lost coverage on changed winner")
	}
	// A different pool must never inherit either the bitmap or the fast path.
	s.Pool = strings.Repeat("d", 32)
	s.When += 4 * 3600
	clock.up += 4 * 3600
	s.remember(path, sample{}, clock)
	if readExitHint(path).Pool != h.Pool {
		t.Fatal("pool switch bypassed ordinary write budget")
	}
	s.When += 8 * 3600
	clock.up += 8 * 3600
	s.remember(path, sample{}, clock)
	if h := readExitHint(path); h.Pool != s.Pool || h.seen(0) || !h.seen(6) {
		t.Fatal("cross-pool progress leak")
	}
}

func TestAutoIgnoreBadHint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hint")
	h := exitHint{At: 1800000000, Pool: strings.Repeat("c", 32), Slot: 4, Seen: []byte{8}}
	raw, _ := json.Marshal(h)
	for _, data := range [][]byte{nil, raw[:len(raw)-1], append(raw, bytes.Repeat([]byte{' '}, 512)...),
		bytes.Replace(raw, []byte(`"Slot":4`), []byte(`"Slot":9`), 1),
		bytes.Replace(raw, []byte(`"Slot":4`), []byte(`"Slot":3`), 1)} {
		if err := save(path, data); err != nil || readExitHint(path).At != 0 {
			t.Fatal("accepted bad hint", err)
		}
	}
	for _, tc := range []struct {
		n    int
		pool string
		now  int64
	}{{8, h.Pool, h.At - 1}, {8, h.Pool, h.At + expireAfter}, {8, "changed", h.At}, {2, h.Pool, h.At}, {69, h.Pool, h.At}} {
		s := sample{Pool: tc.pool}
		s.restore(h, tc.n, tc.now)
		if s.resume != 0 || s.History != nil {
			t.Fatal("stale or mismatched nomination accepted", tc)
		}
	}
}

func TestHintLongInterval(t *testing.T) {
	const start = 1800000000
	for _, mins := range []int{60, 240, 360, 1440, 4320} {
		p := testPool(69)
		p.Minutes = mins
		path := filepath.Join(t.TempDir(), "hint")
		last := sample{Pool: strings.Repeat("a", 32)}
		for k := range 2 {
			now := int64(start + k*(mins*60+5))
			s := p.autoSelect(0, last, now, false, func(i int) int { return 100 + i })
			s.When = now + 1
			s.remember(path, last, hintClock{})
			if got := readExitHint(path).Slot; got != k {
				t.Fatalf("%d minutes, round %d, slot %d", mins, k+1, got)
			}
			if mins == 240 && s.History[0].Good != k+1 {
				t.Fatal("normal timer drift discarded the previous four-hour check")
			}
			if mins > 240 && s.History[0].Good != 1 {
				t.Fatal("unrelated speed samples combined")
			}
			last = s
		}
		prev := last
		prev.Choice = -1
		fresh := path + ".other"
		last.remember(fresh, prev, hintClock{})
		prev.Choice = 1
		last.remember(fresh, prev, hintClock{})
		prev.Choice = last.Choice
		prev.Pool = strings.Repeat("b", 32)
		last.remember(fresh, prev, hintClock{})
		if readExitHint(fresh).Slot != 0 {
			t.Fatal("unconfirmed nomination saved")
		}
	}
}

func TestHintClockCorrection(t *testing.T) {
	const now = 1800000000
	path := filepath.Join(t.TempDir(), "hint")
	s := sample{Pool: strings.Repeat("b", 32), History: []quality{{At: now, Good: 2}}}
	s.When = now + 8*86400
	s.writeHint(path, hintClock{}, true)
	clk := hintClock{deadline: path + ".uptime", up: 500}
	s.When = now
	s.writeHint(path, clk, true)
	if readExitHint(path).At <= now {
		t.Fatal("untrusted clock replaced hint")
	}
	clk.synced = true
	s.writeHint(path, clk, true)
	if readExitHint(path).At != now {
		t.Fatal("synced clock couldn't replace future hint")
	}
	for _, jump := range []int64{8 * 86400, -8 * 86400, 9 * 86400} {
		s.When = now + jump
		clk.up++
		s.writeHint(path, clk, true)
		if readExitHint(path).At != now {
			t.Fatal("clock oscillation bypassed write budget")
		}
	}
	clk.up = 500 + writeGap
	s.writeHint(path, clk, true)
	if readExitHint(path).At != s.When {
		t.Fatal("uptime budget never reopened")
	}
}
