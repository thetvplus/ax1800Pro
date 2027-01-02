package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

// A position is not a node identity. Reuse an exit only when the entire
// saved node (including its connection settings) still matches.
const liveExit = run + "/active-id"
const savedExit = data + "/active-id"

func exitID(n node) []byte {
	b, err := json.Marshal(n)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(b)
	return sum[:]
}

func readExitID(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, sha256.Size+1))
	if err != nil || len(b) != sha256.Size {
		return nil
	}
	return b
}

// Keep only pending changes in RAM. Retry on a successful scheduled check
// when a switch fell inside the flash write cooldown.
func rememberExit(n node, explicit bool) {
	checkpointExit(savedExit, liveExit, exitID(n), explicit, time.Now())
}

func checkpointExit(path, pending string, id []byte, explicit bool, now time.Time) {
	if len(id) != sha256.Size {
		return
	}
	previous := readExitID(path)
	saved := bytes.Equal(previous, id)
	if !saved {
		info, err := os.Stat(path)
		if explicit || len(previous) == 0 || err == nil && now.Sub(info.ModTime()) >= progressGap*time.Second {
			saved = save(path, id) == nil
		}
	}
	if saved {
		_ = os.Remove(pending)
	} else if !bytes.Equal(readExitID(pending), id) {
		_ = save(pending, id)
	}
}

// Only move the group's initial selection. AX-n labels and the scoring
// history still refer to the original, stable order of proxies.
func preferExit(names []string, p profile, id []byte) {
	if len(id) != sha256.Size || len(names) != len(p.plan().Order) {
		return
	}
	for i, index := range p.plan().Order {
		if bytes.Equal(id, exitID(p.Nodes[index])) {
			name := names[i]
			copy(names[1:i+1], names[:i])
			names[0] = name
			return
		}
	}
}

const (
	exitHintPath = data + "/exit-hint.json"
	milestoneGap = 3600
	progressGap  = 4 * 3600
	writeGap     = 12 * 3600
	refreshAfter = 7 * 24 * 3600
	expireAfter  = 2 * refreshAfter
)

// Persist one nomination and a bitmap, never node names, credentials, URLs,
// failure counts or scores from a possibly very different uplink.
type exitHint struct {
	At   int64
	Pool string
	Slot int // one-based AX-n, zero for coverage without a confirmed nominee
	Seen []byte
}

// prepare() emits JSON in runtime slot order. Hash only the proxies and
// probe target, once per new history. DNS and routing changes are unrelated.
func readPool(path, target string) (string, []uint16) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil
	}
	defer f.Close()
	b, err := bounded(f, maxProfile)
	var cfg struct{ Proxies json.RawMessage }
	if err != nil || json.Unmarshal(b, &cfg) != nil || len(cfg.Proxies) < 3 || cfg.Proxies[0] != '[' {
		return "", nil
	}
	h := sha256.New()
	h.Write([]byte(target))
	h.Write(cfg.Proxies)
	var proxies []struct{ Server string }
	if json.Unmarshal(cfg.Proxies, &proxies) != nil || len(proxies) > maxNodes {
		return "", nil
	}
	// Group locally by the configured host. No DNS requests, hostnames or
	// credentials in the history. Keep distinct aliases for every proxy.
	groups := make(map[string]uint16)
	entries := make([]uint16, len(proxies))
	for i, proxy := range proxies {
		key := strings.ToLower(strings.TrimSuffix(proxy.Server, "."))
		if key == "" {
			return "", nil
		}
		if _, ok := groups[key]; !ok {
			groups[key] = uint16(len(groups))
		}
		entries[i] = groups[key]
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:16]), entries
}

func readExitHint(path string) exitHint {
	f, err := os.Open(path)
	if err != nil {
		return exitHint{}
	}
	defer f.Close()
	b, err := bounded(f, 512)
	var h exitHint
	if err != nil || json.Unmarshal(b, &h) != nil || h.At <= 0 || len(h.Pool) != 32 ||
		h.Slot < 0 || h.Slot > maxNodes || len(h.Seen) > (maxNodes+7)/8 ||
		len(bytes.Trim(h.Seen, "\x00")) == 0 || h.Slot > len(h.Seen)*8 || h.Slot > 0 && !h.seen(h.Slot-1) {
		return exitHint{}
	}
	return h
}

func (h exitHint) seen(i int) bool { return h.Seen[i/8]&(1<<(i%8)) != 0 }

func (h exitHint) matches(pool string, n int, now int64) bool {
	return pool != "" && pool == h.Pool && n > 0 && h.Slot <= n &&
		len(h.Seen) == (n+7)/8 && (n%8 == 0 || h.Seen[n/8]>>(n%8) == 0) &&
		h.At <= now && now-h.At < expireAfter
}

func (s *sample) restore(h exitHint, n int, now int64) {
	if !h.matches(s.Pool, n, now) {
		return
	}
	s.resume = h.Slot
	s.History = make([]quality, n)
	for i := range s.History {
		if h.seen(i) {
			// Older than any real measurement, newer than an unseen slot.
			s.History[i].At = 1
		}
	}
}

// Wall time can jump on a travel router. A boot-local, monotonic
// deadline keeps a correction or a monitor restart from increasing writes.
type hintClock struct {
	synced   bool
	up       int64
	deadline string
}

func bootHintClock() hintClock {
	var info syscall.Sysinfo_t
	_ = syscall.Sysinfo(&info)
	return hintClock{exists(timeValidFile), int64(info.Uptime), run + "/hint-deadline"}
}

// A short session may end after one round. Retain visited slots independently
// of whether the same exit has won two consecutive rounds.
func (s sample) remember(path string, last sample, clock hintClock) {
	i := s.Choice
	confirmed := last.When > 0 && last.When <= s.When && last.Pool == s.Pool && last.Choice == i &&
		i >= 0 && i < len(last.History) && len(last.History) == len(s.History) && last.History[i].Good > 0
	s.writeHint(path, clock, confirmed)
}

func (s sample) writeHint(path string, clock hintClock, confirmed bool) {
	n := len(s.History)
	if len(s.Pool) != 32 || n > maxNodes || s.Choice < 0 || s.Choice >= n || s.History[s.Choice].Good < 1 {
		return
	}
	old := readExitHint(path)
	age := s.When - old.At
	if age < 0 && clock.synced {
		// Replace an unusable future record even if its contents match.
		age = refreshAfter
	}
	if age < milestoneGap {
		return
	}
	h := exitHint{At: s.When, Pool: s.Pool, Seen: make([]byte, (n+7)/8)}
	same := old.matches(s.Pool, n, s.When)
	if same {
		// A runtime reset must not shrink the durable bitmap for this pool.
		copy(h.Seen, old.Seen)
		h.Slot = old.Slot
	}
	if confirmed {
		h.Slot = s.Choice + 1
	}
	complete := true
	for i, q := range s.History {
		if q.At > 0 {
			h.Seen[i/8] |= 1 << (i % 8)
		}
		complete = complete && h.seen(i)
	}
	gap := int64(writeGap)
	if same {
		advanced := !bytes.Equal(old.Seen, h.Seen)
		switch {
		case advanced && complete, old.Slot == 0 && confirmed:
			gap = milestoneGap
		case advanced:
			gap = progressGap
		case old.Slot == h.Slot:
			gap = refreshAfter
		}
	}
	if age < gap {
		return
	}
	if clock.deadline != "" {
		var next int64
		b, _ := os.ReadFile(clock.deadline)
		// Store the original 12-hour deadline for upgrade compatibility.
		// Clock corrections never shorten the elapsed-time guard.
		if json.Unmarshal(b, &next) == nil && clock.up+writeGap-min(gap, writeGap) < next {
			return
		}
		if clock.up <= 0 || saveJSON(clock.deadline, clock.up+writeGap) != nil {
			return
		}
	}
	_ = saveJSON(path, h)
}
