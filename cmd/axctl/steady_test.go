package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestKeepWorkingExit(t *testing.T) {
	for _, auto := range []bool{false, true} {
		a := single(0)
		a.Auto = auto
		a.Order = []int{0, 1, 2, 3, 4}
		for _, delay := range []int{190, 1800, 4900} {
			s, err := a.measureExit(4, sample{}, false, func(i int) int {
				if i == 4 {
					return delay
				}
				return 45
			})
			if err != nil || s.Choice != 4 {
				t.Fatalf("usable P5 replaced, auto=%t delay=%d: %+v %v", auto, delay, s.checkResult, err)
			}
			if !auto && !slices.Equal(s.Delay, []int{-1, -1, -1, -1, delay}) {
				t.Fatalf("tested standby exits: %v", s.Delay)
			}
		}
	}
}

func TestWatchPublishFailure(t *testing.T) {
	dir := t.TempDir()
	old := sampleProfile(t)
	old.Enabled = true
	old.Plan = single(0)
	old.Plan.Order = []int{0, 1}
	old.Selected = 0
	next := old
	next.Plan.Order = []int{1, 0}
	next.Selected = 1
	if err := saveJSON(dir+"/current.json", old); err != nil {
		t.Fatal(err)
	}
	// A directory in place of the destination makes rename fail, even as root.
	blocked := t.TempDir()
	calls := 0
	err := update(old, next, dir, func(from, to profile) error {
		calls++
		return publishWatch(blocked, watchPlan{plan: to.Plan, Aliases: []int{1, 0}})
	})
	saved, readErr := load(dir + "/current.json")
	if calls != 1 || err != diskErr || readErr != nil || !sameProfile(old, saved) {
		t.Fatal("unpublished edit was reversed or persisted", calls, err, readErr)
	}
}

func TestExitCheckpoint(t *testing.T) {
	file := filepath.Join(t.TempDir(), "active-id")
	pending := filepath.Join(t.TempDir(), "active-id")
	first, second := exitID(node{"name": "a"}), exitID(node{"name": "b"})
	checkpointExit(file, pending, first, true, time.Now())
	info, e := os.Stat(file)
	if e != nil || info.Mode().Perm() != 0600 || info.Size() != 32 {
		t.Fatal("unsafe checkpoint", e)
	}
	now := info.ModTime()
	checkpointExit(file, pending, first, true, now)
	checkpointExit(file, pending, second, false, now.Add(4*time.Hour-time.Second))
	again, e := os.Stat(file)
	if e != nil || !os.SameFile(info, again) || !bytes.Equal(readExitID(file), first) || !bytes.Equal(readExitID(pending), second) {
		t.Fatal("duplicate or early flash write", e)
	}
	// Switching back before the deadline must cancel the pending save.
	checkpointExit(file, pending, first, false, now.Add(4*time.Hour-time.Second))
	if exists(pending) {
		t.Fatal("stale pending exit")
	}
	checkpointExit(file, pending, second, false, now.Add(4*time.Hour-time.Second))
	checkpointExit(file, pending, second, false, now.Add(4*time.Hour))
	if !bytes.Equal(readExitID(file), second) || exists(pending) {
		t.Fatal("missing checkpoint")
	}
	if save(file, make([]byte, 33)) != nil || readExitID(file) != nil {
		t.Fatal("oversized checkpoint accepted")
	}
	blocked := t.TempDir()
	checkpointExit(blocked, pending, first, false, now)
	if !bytes.Equal(readExitID(pending), first) {
		t.Fatal("failed flash save lost the active exit")
	}
}

func TestPriorityHotEdit(t *testing.T) {
	p := profile{Enabled: true, Plan: single(0)}
	for i := range 5 {
		p.Nodes = append(p.Nodes, node{"name": label(i), "server": "test.invalid", "port": 100 + i})
	}
	p.Plan.Order = []int{0, 1, 2, 3, 4}
	q := p
	q.Plan.Order = []int{4, 0, 1, 2, 3}
	w, m, ok := hotOrder(p, q, watchPlan{plan: p.Plan}, 4)
	if !ok || !slices.Equal(w.Aliases, q.Plan.Order) {
		t.Fatal("move P5 to P1", w)
	}
	last := sample{checkResult: checkResult{When: 123, Choice: 4, Delay: []int{1, 2, 3, 4, 5}}}
	last = reorderLast(last, m)
	if last.Choice != 0 || last.When != 123 || !slices.Equal(last.Delay, []int{5, 1, 2, 3, 4}) {
		t.Fatal(last)
	}
	next := q
	next.Plan.Order = []int{1, 4, 0}
	next.Plan.Ranks = []int{1, 3, 5}
	w, m, ok = hotOrder(q, next, w, 0)
	last = reorderLast(last, m)
	if !ok || !slices.Equal(w.Aliases, []int{1, 4, 0}) || last.Choice != 1 || !slices.Equal(last.Delay, []int{2, 5, 1}) {
		t.Fatal("second edit", w, last)
	}
	var round watchPlan
	if json.Unmarshal(marshal(w), &round) != nil || !round.valid(5) || !round.validAliases() || !slices.Equal(round.Aliases, w.Aliases) {
		t.Fatal(round)
	}
	var request plan
	if json.Unmarshal(marshal(w), &request) != nil || !slices.Equal(request.Ranks, []int{1, 3, 5}) {
		t.Fatal(request)
	}
	for _, ranks := range [][]int{{0, 3, 5}, {1, 1, 3}, {1, 3, 2}, {1, 2, 6}, {1, 2}} {
		request.Ranks = ranks
		if request.valid(5) {
			t.Fatal("invalid priority list", ranks)
		}
	}
	for _, aliases := range [][]int{{-1, 2, 3}, {1, 1, 2}, {1, 2, maxNodes}, {2}} {
		round.Aliases = aliases
		if round.validAliases() {
			t.Fatal("invalid controller aliases", aliases)
		}
	}
	one := next
	one.Plan = single(4)
	if _, _, ok := hotOrder(next, one, w, 1); !ok {
		t.Fatal("could not clear all standbys")
	}
	if _, _, ok := hotOrder(next, one, w, 0); ok {
		t.Fatal("removed active endpoint silently")
	}
	one.Nodes = slices.Clone(next.Nodes)
	one.Nodes[4] = node{"name": label(4), "server": "changed.invalid", "port": 104}
	if _, _, ok := hotOrder(next, one, w, 1); ok {
		t.Fatal("reused changed endpoint")
	}
	one = next
	one.Routes.Mode = "global"
	if _, _, ok := hotOrder(next, one, w, 1); ok {
		t.Fatal("ignored new routing")
	}
	// Cold startup must preserve the matching node without changing AX-n.
	names := []string{"AX-1", "AX-2", "AX-3"}
	preferExit(names, next, exitID(p.Nodes[4]))
	if !slices.Equal(names, []string{"AX-2", "AX-1", "AX-3"}) {
		t.Fatal(names)
	}
	preferExit(names, next, exitID(p.Nodes[3]))
	if names[0] != "AX-2" {
		t.Fatal("removed exit resurrected")
	}
	// A refreshed subscription removes P3. P5 must not become P2.
	refreshed := profile{Nodes: p.Nodes[:4]}
	if remap(next, &refreshed) != nil || !slices.Equal(refreshed.Plan.Ranks, []int{1, 5}) || !slices.Equal(refreshed.Plan.Order, []int{1, 0}) {
		t.Fatal(refreshed.Plan)
	}
}

func TestCheckSecondSite(t *testing.T) {
	for _, target := range []string{"cloudflare", "gstatic"} {
		for _, backup := range []bool{true, false} {
			a := single(0)
			a.Order = []int{0, 1}
			a.Target = target
			path := filepath.Join(t.TempDir(), "ctrl")
			l, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			// Return a failure for the first site on AX-5. AX-3 is the
			// standby and must never be contacted when site two works.
			calls := make(chan string, 8)
			srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/proxies/AX-OUT":
					fmt.Fprint(w, `{"now":"AX-5"}`)
				case "/proxies/AX-5/delay":
					url := r.URL.Query().Get("url")
					calls <- url
					if url == a.url() || !backup {
						http.Error(w, "failed", 503)
						return
					}
					fmt.Fprint(w, `{"delay":850}`)
				case "/proxies/AX-3/delay":
					calls <- "standby"
					fmt.Fprint(w, `{"delay":850}`)
				case "/proxies/AX-5", "/proxies/AX-3":
					fmt.Fprintf(w, `{"extra":{%q:{"alive":true,"history":[{"delay":850}]},%q:{"alive":true,"history":[{"delay":850}]}}}`, plan{Target: "gstatic"}.url(), single(0).url())
				default:
					t.Error("unexpected controller operation", r.URL.Path)
					http.Error(w, "bad path", 400)
				}
			})}
			go srv.Serve(l)
			c := localAPI(path)
			c.aliases = []int{4, 2}
			result, err := c.measure(a, a.url(), sample{}, false)
			c.client.CloseIdleConnections()
			srv.Close()
			close(calls)
			var seen []string
			for x := range calls {
				seen = append(seen, x)
			}
			if err != nil || len(seen) < 2 || seen[0] != a.url() || seen[1] == a.url() ||
				backup && (len(seen) != 2 || result.Choice != 0) || !backup && (len(seen) != 3 || seen[2] != "standby" || result.Choice != 1) {
				t.Fatal(seen, result, err)
			}
		}
	}
}
