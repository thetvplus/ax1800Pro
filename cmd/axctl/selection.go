package main

import (
	"errors"
	"fmt"
	"slices"
	"sync"
)

// Both strategies share a per-round probe budget. Manual slots are ordered
// by the user. Automatic slots span the subscription, in stable runtime order.
const probeBudget = 5

const (
	// Include wake-up jitter and probe duration in a four-hour schedule.
	speedWindow   = 4*3600 + 5*60
	historyWindow = 24 * 3600
)

func remap(old profile, next *profile) error {
	a := old.plan()
	if len(old.Nodes) == 0 {
		a.Auto = true
	}
	indices := make(map[string]int, len(next.Nodes))
	for i, n := range next.Nodes {
		indices[fmt.Sprint(n["name"])] = i
	}
	var order, ranks []int
	// Preserve AX-n aliases on reordering, including the currently working exit.
	if len(old.Nodes) > 0 {
		for pos, idx := range a.Order {
			name := fmt.Sprint(old.Nodes[idx]["name"])
			if ni, ok := indices[name]; ok {
				order = append(order, ni)
				if len(a.Ranks) > 0 {
					ranks = append(ranks, a.Ranks[pos])
				}
				delete(indices, name)
			}
		}
	}
	if a.Auto {
		for i, n := range next.Nodes {
			if _, newNode := indices[fmt.Sprint(n["name"])]; newNode {
				order = append(order, i)
			}
		}
	}
	if len(order) == 0 {
		if old.Enabled {
			return errors.New("原优先节点均已移除，先停用代理再导入")
		}
		order = []int{0}
	}
	a.Order = order
	a.Ranks = ranks
	next.Plan = a
	next.Selected = order[0]
	return nil
}

// Enabling auto mode without a hand-picked list includes all candidates.
// Reapplying an existing automatic plan must not reshuffle runtime slots.
func (a *plan) usePool(old profile) {
	a.Auto = true
	if old.Plan.Auto {
		a.Order = old.Plan.Order
		return
	}
	a.Order = make([]int, len(old.Nodes))
	for i := range a.Order {
		a.Order[i] = i
	}
}

// Only the latest round and a coverage count go to LuCI. Per-slot statistics
// stay in the existing, atomically replaced tmpfs file, even for manual probes.
type checkResult struct {
	When    int64
	Delay   []int
	Reason  string
	Choice  int
	Slots   []int  `json:",omitempty"`
	Covered int    `json:",omitempty"`
	Target  string `json:",omitempty"`
}

type sample struct {
	checkResult
	History []quality `json:",omitempty"`
	Pool    string    `json:",omitempty"`
	Entries []uint16  `json:"entries,omitempty"` // anonymous server groups, tmpfs only
	resume  int       // one-based nominee for the first round only
	started int       // current logical slot before measurement, never persisted
}

// Probe in priority order. Values are -1 for skipped, 0 for failed, >0 for milliseconds.
func choose(a plan, measure func(int) int) (int, []int) {
	best := -1
	delays := make([]int, len(a.Order))
	for i := range delays {
		delays[i] = -1
	}
	for i := range a.Order {
		d := measure(i)
		delays[i] = d
		if d <= 0 {
			continue
		}
		if d <= a.MaxMS {
			return i, delays
		}
		if best < 0 || d < delays[best] {
			best = i
		}
	}
	return best, delays
}

// A slot is an AX-n runtime alias, never a node name or subscription URL.
// Keep the time of the last attempt even after its score expires, so that
// long check intervals and large pools still rotate fairly.
type quality struct {
	At      int64 `json:"t"`
	Mean    int   `json:"m,omitempty"`
	Jitter  int   `json:"j,omitempty"`
	Penalty int   `json:"p,omitempty"`
	Good    int   `json:"g,omitempty"` // consecutive successes, capped at two
}

func (q quality) score() int { return q.Mean + q.Jitter/2 + q.Penalty }

func (q *quality) observe(now int64, ms int) {
	// A traveller's link can change completely between two visits to the
	// same slot. Keep older results for nominations, not as a veto on a
	// newly fast sample. Require another success to confirm it.
	if now-q.At > speedWindow {
		q.Mean, q.Jitter, q.Good = 0, 0, 0
	}
	q.At = now
	if ms <= 0 {
		q.Good = 0
		q.Penalty = q.Penalty/2 + 300
		return
	}
	if q.Mean == 0 {
		q.Mean = ms
	} else {
		change := max(ms-q.Mean, q.Mean-ms)
		q.Jitter = (q.Jitter + change) / 2
		q.Mean = (q.Mean + ms) / 2
	}
	q.Penalty /= 2
	q.Good = min(2, q.Good+1)
}

// Above the target allow smaller gains, but never chase a few ms of noise.
func improves(base, candidate, limit int) bool {
	factor := 5
	if base > limit {
		factor = 10
	}
	return base-candidate >= 30 && (base-candidate)*factor >= base
}

func (s *sample) candidates(current, limit int, now int64, urgent bool, resume int) {
	n := len(s.History)
	backup := -1
	for i, q := range s.History {
		if q.At > now {
			s.History[i] = quality{}
			continue
		}
		if q.At == 0 {
			continue
		}
		s.Covered++
		if now-q.At > historyWindow {
			s.History[i] = quality{At: q.At}
		} else if i != current && q.Good > 0 && (backup < 0 || q.score() < s.History[backup].score()) {
			backup = i
		}
	}
	active := s.History[current]
	stable := active.Good >= 2 && active.score() <= limit && now-active.At <= speedWindow
	budget := min(n, probeBudget)
	if !urgent && stable && s.Covered == n && n > probeBudget {
		budget--
	}
	s.Slots = []int{current}
	// During discovery only spend a slot on a known alternative for recovery
	// or to confirm a promising result. Never add a separate confirmation run.
	if i := resume - 1; i >= 0 && i < n && i != current {
		s.Slots = append(s.Slots, i)
	} else if backup >= 0 && (urgent || active.Good == 0 || s.Covered == n || improves(active.score(), s.History[backup].score(), limit)) {
		s.Slots = append(s.Slots, backup)
	}
	anchors := len(s.Slots)
	var groups []uint16
	if n > probeBudget && len(s.Entries) == n && slices.ContainsFunc(s.Entries, func(g uint16) bool { return g != s.Entries[0] }) {
		groups = s.Entries
	}
	for k := 0; len(s.Slots) < budget; k++ {
		start := 0
		if n > probeBudget {
			start = int(now%int64(n)) + k*n/(probeBudget-1)
		}
		s.Slots = append(s.Slots, s.explore(start, anchors, now, groups))
	}
}

// Age always wins. For equally old slots, try unrepresented servers first,
// then servers seen only via the current exit or a nominated alternative.
// Ports and SNI can lead to different exits, so never merge the slots.
func (s *sample) explore(start, anchors int, now int64, groups []uint16) int {
	n := len(s.History)
	best, priority := -1, 0
	var tied []int
	for j := range n {
		i := (start + j) % n
		if slices.Contains(s.Slots, i) || best >= 0 && s.History[i].At > s.History[best].At {
			continue
		}
		rank := 0
		if groups != nil {
			for k, slot := range s.Slots {
				if groups[slot] == groups[i] {
					rank = 1
					if k >= anchors {
						rank = 2
						break
					}
				}
			}
		}
		if best < 0 || s.History[i].At < s.History[best].At || rank < priority {
			best, priority = i, rank
			tied = tied[:0]
		}
		if groups != nil && groups[i] == groups[best] {
			tied = append(tied, i)
		}
	}
	// Feed order often clusters the same server. Rotate within it too.
	if len(tied) > 1 {
		return tied[int(now/int64(n))%len(tied)]
	}
	return best
}

func (a plan) autoSelect(current int, last sample, now int64, urgent bool, measure func(int) int) sample {
	s := sample{History: make([]quality, len(a.Order)), Pool: last.Pool, Entries: last.Entries}
	if len(last.History) == len(a.Order) {
		copy(s.History, last.History)
	}
	s.candidates(current, a.MaxMS, now, urgent, last.resume)
	// Two workers share the same small probe budget. Score in slot
	// order so completion timing cannot break ties.
	s.Delay = make([]int, len(s.Slots))
	jobs := make(chan int, len(s.Slots))
	for k := range s.Slots {
		jobs <- k
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(2, len(s.Slots)) {
		wg.Go(func() {
			for k := range jobs {
				s.Delay[k] = measure(s.Slots[k])
			}
		})
	}
	wg.Wait()
	s.Choice = -1
	for k, i := range s.Slots {
		d := s.Delay[k]
		q := &s.History[i]
		if q.At == 0 {
			s.Covered++
		}
		q.observe(now, d)
		if d <= 0 {
			continue
		}
		// Ranking is for failover only. Slot zero in the sample is always
		// the active exit, including the first check after a restart.
		if s.Delay[0] > 0 {
			s.Choice = current
			continue
		}
		if s.Choice < 0 || q.score() < s.History[s.Choice].score() {
			s.Choice = i
		}
	}
	return s
}
