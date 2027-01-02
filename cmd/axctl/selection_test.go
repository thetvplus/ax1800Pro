package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDefaultSelection(t *testing.T) {
	p := sampleProfile(t)
	if err := remap(profile{}, &p); err != nil || !p.Plan.Auto || !slices.Equal(p.Plan.Order, []int{0, 1}) || !p.valid() {
		t.Fatal("first import must include both candidates", err)
	}
	p.Enabled = true
	q := sampleProfile(t)
	q.Nodes = []node{q.Nodes[1], q.Nodes[0]}
	q.Enabled = true
	if err := remap(p, &q); err != nil || !slices.Equal(q.Plan.Order, []int{1, 0}) || !q.valid() || !sameRuntime(p, q) {
		t.Fatal("a reordered feed interrupted forwarding", err, q.Plan)
	}
	q.Nodes = []node{{"name": "new", "type": "http", "server": "example.net", "port": 443}}
	if err := remap(p, &q); err != nil || !q.Plan.Auto || !q.valid() {
		t.Fatal("auto replacement", err)
	}
	if _, ok := config(q)["external-controller-unix"]; ok {
		t.Fatal("started monitor for one endpoint")
	}
	m := p
	m.Plan.Auto = false
	if sameRuntime(p, m) || !sameForwarding(p, m) {
		t.Fatal("same pool changed mode without restarting monitor only")
	}
	invalid := p
	invalid.Plan.Order = []int{0}
	if invalid.valid() {
		t.Fatal("incomplete auto pool")
	}
	invalid.Plan.Order = nil
	if invalid.valid() {
		t.Fatal("damaged auto pool interpreted as legacy single")
	}
	var legacy plan
	if err := json.Unmarshal([]byte(`{"Order":[1,0],"Minutes":60,"From":"00:00","To":"00:00","Target":"cloudflare","MaxMS":350}`), &legacy); err != nil || legacy.Auto || !legacy.valid(2) {
		t.Fatal("legacy manual plan")
	}
}
func testPool(n int) plan {
	a := single(0)
	a.Auto = true
	a.Order = make([]int, n)
	for i := range a.Order {
		a.Order[i] = i
	}
	return a
}

func TestAutoRotation(t *testing.T) {
	for _, n := range []int{2, 5, 6, 15, 69, 512} {
		a := testPool(n)
		var previous sample
		seen := map[int]bool{}
		for round := 0; round < n; round++ {
			var mu sync.Mutex
			calls := map[int]bool{}
			result := a.autoSelect(0, previous, 1000+int64(round)*1800, false, func(i int) int {
				mu.Lock()
				defer mu.Unlock()
				if i >= n || i < 0 || calls[i] {
					t.Errorf("duplicate or invalid probe %d/%d", i, n)
				}
				seen[i], calls[i] = true, true
				return 100 + i
			})
			if len(calls) != min(n, 5) || !calls[0] || result.Choice != 0 || len(result.Delay) != len(calls) || result.Covered != len(seen) {
				t.Fatal("probe budget", n, result)
			}
			previous = result
			if len(seen) == n {
				if round+1 != (n-1+3)/4 {
					t.Fatal("wasted discovery slots", n, round+1)
				}
				break
			}
		}
		if len(seen) != n {
			t.Fatalf("starved %d nodes", n-len(seen))
		}
	}
	p := testPool(10)
	a := p.autoSelect(0, sample{}, 1000, false, func(i int) int { return 0 })
	if a.Choice != -1 {
		t.Fatal("all failed")
	}
	b := p.autoSelect(0, a, 2800, false, func(i int) int {
		if i == 6 {
			return 95
		}
		return 0
	})
	if b.Choice != 6 {
		t.Fatal("did not rotate past dead group", b)
	}
}
func TestAutomaticChoice(t *testing.T) {
	for _, tc := range []struct {
		ms           []int
		active, want int
	}{
		{[]int{0, 112, 80}, 0, 2},
		{[]int{70, 65, 84}, 2, 2},
		{[]int{65, 140, 105}, 2, 2},
		{[]int{160, 170, 195}, 2, 2},
		{[]int{351, 350}, 0, 0},
		{[]int{515, 500}, 0, 0},
		{[]int{520, 465, 0}, 0, 0},
		{[]int{0, 0, 0}, 1, -1},
		{[]int{0, 115, 115}, 0, 1},
	} {
		t.Run(fmt.Sprint(tc.ms), func(t *testing.T) {
			s := testPool(len(tc.ms)).autoSelect(tc.active, sample{}, 1000, false, func(i int) int { return tc.ms[i] })
			if s.Choice != tc.want {
				t.Fatalf("got %d, want %d", s.Choice, tc.want)
			}
		})
	}
}

func TestAutoStableDay(t *testing.T) {
	p := testPool(69)
	var s sample
	total := 0
	var last [69]int
	// After discovery allow ceil((69-2)/2) more rounds for a second pass.
	for round := 1; round <= 51; round++ {
		s = p.autoSelect(0, s, 1800*int64(round), false, func(i int) int { return 160 + i })
		for _, i := range s.Slots {
			last[i] = round
		}
		total += len(s.Delay)
		if round == 48 && total != 209 {
			t.Fatal("unexpected number of checks in 24 hours", total)
		}
		if s.Choice != 0 || round == 17 && s.Covered != 69 || round > 17 && len(s.Slots) != 4 {
			t.Fatal(round, s.checkResult)
		}
	}
	if slices.Min(last[:]) <= 17 {
		t.Fatal("starved after discovery", last)
	}
	fail := p.autoSelect(0, s, 52*1800, true, func(i int) int {
		if i == 1 {
			return 215
		}
		return 0
	})
	if fail.Choice != 1 || len(fail.Slots) != 5 {
		t.Fatal("urgent probe did not recover via the known backup", fail.checkResult)
	}
}

func TestAutoConfirmAndRecover(t *testing.T) {
	p := testPool(69)
	measure := func(i int) int {
		if i == 0 {
			return 230
		}
		return 420
	}
	s := p.autoSelect(0, sample{}, 1800, false, measure)
	challenger := -1
	for i, q := range s.History {
		if q.At == 0 {
			challenger = i
			break
		}
	}
	fast := func(i int) int {
		if i == challenger {
			return 105
		}
		return measure(i)
	}
	for round := 2; round <= 17; round++ {
		s = p.autoSelect(0, s, int64(round)*1800, false, fast)
		if s.Choice != 0 {
			t.Fatalf("switched on a single lucky sample in round %d", round)
		}
		if s.History[challenger].At != 0 {
			break
		}
	}
	now := s.History[0].At + 1800
	if next := p.autoSelect(0, s, now, false, fast); next.Choice != 0 || !slices.Contains(next.Slots, challenger) {
		t.Fatal("faster backup must be rechecked without displacing a live exit", next.checkResult)
	}
	if next := p.autoSelect(0, s, now, false, measure); next.Choice != 0 || !slices.Contains(next.Slots, challenger) {
		t.Fatal("did not discard a one-off win", next.checkResult)
	}
	if next := p.autoSelect(0, s, now, true, func(int) int { return 0 }); next.Choice != -1 {
		t.Fatal("used stale results during an outage", next.checkResult)
	}
}

func TestAutoQuality(t *testing.T) {
	p := testPool(3)
	run := func(last sample, now int64, ms ...int) sample {
		return p.autoSelect(0, last, now, false, func(i int) int { return ms[i] })
	}
	stable := run(sample{}, 1000, 170, 400, 410)
	// Transient spikes, a failure followed by a fast reading, and a
	// confirmed reliable backup. No new connections go to a failed slot.
	stable = run(stable, 2800, 175, 0, 180)
	if next := run(stable, 4600, 0, 65, 170); next.Choice != 2 {
		t.Fatal("ignored recent failure", next.checkResult)
	}
	jitter := run(sample{}, 1000, 120, 520, 160)
	if next := run(jitter, 2800, 0, 80, 185); next.Choice != 2 {
		t.Fatal("ignored jitter", next.checkResult)
	}
	if next := run(jitter, 1000+5*3600, 0, 80, 185); next.Choice != 1 {
		t.Fatal("old latency hid a newly fast route", next.checkResult)
	}
	for _, now := range []int64{100, 1000 + 25*3600} {
		if next := run(stable, now, 0, 65, 170); next.Choice != 1 || next.History[1].Penalty != 0 {
			t.Fatal("expired/future sample reused", next)
		}
	}
}

func TestAutoEntrySpread(t *testing.T) {
	p := testPool(69)
	// A small entry sits between two large contiguous groups.
	groups := make([]uint16, 69)
	for i := range groups {
		if i >= 41 {
			groups[i] = 2
		} else if i >= 37 {
			groups[i] = 1
		}
	}
	for _, restored := range []bool{false, true} {
		for offset := range 69 {
			last := sample{Entries: groups}
			if restored {
				last.History = make([]quality, 69)
				for i := range last.History {
					last.History[i].At = 1
				}
			}
			s := p.autoSelect(0, last, 1800000000+int64(offset), false, func(i int) int {
				if i == 0 {
					return 0
				}
				if groups[i] == 1 {
					return 180
				}
				return 800
			})
			var seen [3]bool
			for _, i := range s.Slots {
				seen[groups[i]] = true
			}
			if len(s.Slots) != 5 || s.Slots[0] != 0 || !seen[0] || !seen[1] || !seen[2] || s.Choice < 0 || groups[s.Choice] != 1 {
				t.Fatalf("restored=%v, offset=%d, missed small entry: %+v", restored, offset, s.checkResult)
			}
		}
	}
}

func TestEntryAgeBudgetAndRecovery(t *testing.T) {
	p := testPool(69)
	s := sample{Entries: make([]uint16, 69)}
	s.Entries[1], s.Entries[2] = 1, 2
	seen := make([]int, 69)
	normal := func(i int) int { return 150 + i }
	start := time.Now().Unix() - 52*3600
	for round := 1; round <= 51; round++ {
		s = p.autoSelect(0, s, start+int64(round)*3600, false, normal)
		for j, i := range s.Slots {
			if slices.Contains(s.Slots[:j], i) {
				t.Fatal("duplicate candidate", s.Slots)
			}
			seen[i] = round
		}
		if round == 17 && s.Covered != 69 || round > 17 && len(s.Slots) != 4 || s.Choice != 0 {
			t.Fatalf("round %d: %+v", round, s.checkResult)
		}
	}
	if slices.Min(seen) <= 17 {
		t.Fatal("starved old slot", seen)
	}
	s.When, s.Target = s.History[0].At, p.Target
	b, _ := json.Marshal(s)
	if len(b) >= 4096 || !slices.Equal(decodeCheck(p, b).Entries, s.Entries) {
		t.Fatal("bad tmpfs state", len(b))
	}
	ui, _ := json.Marshal(s.checkResult)
	if bytes.Contains(ui, []byte("entries")) {
		t.Fatal("grouping leaked to UI")
	}
	// An outage still has one shared budget, a healthy fault recheck costs one request.
	var calls atomic.Int32
	if _, err := p.measureExit(0, s, true, func(i int) int { calls.Add(1); return 900 }); err != errHealthyExit || calls.Load() != 1 {
		t.Fatal("unexpected healthy recheck", calls.Load(), err)
	}
	calls.Store(0)
	fault, err := p.measureExit(0, s, true, func(i int) int {
		calls.Add(1)
		if i == 1 {
			return 200
		}
		return 0
	})
	if err != nil || calls.Load() != probeBudget || fault.Choice != 1 {
		t.Fatal("lost backup or exceeded budget", calls.Load(), fault.checkResult, err)
	}
}

func TestAutoConcurrency(t *testing.T) {
	var active, peak atomic.Int32
	s := testPool(69).autoSelect(0, sample{}, 69*1000, false, func(i int) int {
		k := active.Add(1)
		for v := peak.Load(); k > v && !peak.CompareAndSwap(v, k); v = peak.Load() {
		}
		time.Sleep(time.Millisecond)
		active.Add(-1)
		return 200
	})
	if peak.Load() > 2 || !slices.Equal(s.Slots, []int{0, 1, 17, 34, 51}) {
		t.Fatal("unexpected concurrency or spread", peak.Load(), s.Slots)
	}
}

func TestAutoCheckStorage(t *testing.T) {
	p := testPool(69)
	legacy := []byte(`{"When":1010,"Target":"cloudflare","Choice":0,"Slots":[0,9,20,31,44],"Delay":[190,0,500,550,600],"Next":45}`)
	s := decodeCheck(p, legacy)
	if s.Covered != 5 || len(s.History) != 69 || s.History[9].Penalty == 0 {
		t.Fatal("lost old result on update", s.checkResult)
	}
	for i := 1; i < 24; i++ {
		s = p.autoSelect(0, s, 1010+int64(i)*1800, false, func(i int) int { return 190 + i })
	}
	s.When, s.Target = 42500, p.Target
	b, err := json.Marshal(s)
	if err != nil || len(b) >= 4096 {
		t.Fatal("oversized tmpfs state", len(b), err)
	}
	saved := decodeCheck(p, b)
	if len(saved.Delay) != 4 || saved.Covered != 69 || !slices.Equal(saved.History, s.History) {
		t.Fatal("missing reduced round", saved.checkResult)
	}
	ui, err := json.Marshal(saved.checkResult)
	if err != nil || bytes.Contains(ui, []byte("History")) || len(ui) > 300 {
		t.Fatal("per-slot history exposed", len(ui), err)
	}
	wrong := p
	wrong.Target = "gstatic"
	for _, plan := range []plan{wrong, testPool(70), single(0)} {
		if got := decodeCheck(plan, b); got.When != 0 {
			t.Fatal("wrong pool accepted")
		}
	}
	if got := decodeCheck(p, bytes.Replace(legacy, []byte("0,9,"), []byte("0,0,"), 1)); got.When != 0 {
		t.Fatal("duplicate slot accepted")
	}
}

func TestLargeAutoPool(t *testing.T) {
	p := sampleProfile(t)
	p.Nodes = nil
	for i := 0; i < maxNodes; i++ {
		p.Nodes = append(p.Nodes, node{"name": label(i), "server": "example.org", "type": "http", "port": 1000 + i})
	}
	if err := remap(profile{}, &p); err != nil || !p.valid() {
		t.Fatal(err)
	}
	if len(config(p)["proxies"].([]node)) != maxNodes {
		t.Fatal("truncated group")
	}
}
