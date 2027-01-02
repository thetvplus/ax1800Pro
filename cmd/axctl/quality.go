package main

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"
)

// Only aggregate results cross the process boundary, in the router's tmpfs.
// Client observations are advisory. Only an empty station dump can mean idle.
const qualityFile = run + "/radio.json"

type radioQuality struct {
	Freq, Busy            int
	Weak, Loss, Congested bool
}

type radioSnapshot struct {
	Version string
	At      int64
	Quality radioQuality
}

func radioView() *radioQuality {
	var s radioSnapshot
	b, err := os.ReadFile(qualityFile)
	if err != nil || json.Unmarshal(b, &s) != nil || !s.fresh(bootSeconds(), radioVersion()) {
		return nil
	}
	return &s.Quality
}

func (s radioSnapshot) fresh(now int64, ver string) bool {
	return s.At > 0 && now >= s.At && now-s.At <= 360 && s.Version == ver &&
		s.Quality.Busy >= 0 && s.Quality.Busy <= 100
}

type linkReading struct {
	signal, packets, failed int
	rate                    float64
}

// Use the association's boot timestamp for one interval. Do not keep station
// addresses or compare different associations, idle peers or reset counters.
func readLinks(raw string) map[time.Duration]linkReading {
	links := make(map[time.Duration]linkReading)
	for _, block := range strings.Split(raw, "Station ")[1:] {
		var since time.Duration
		r := linkReading{packets: -1, failed: -1}
		active := false
		for line := range strings.SplitSeq(block, "\n") {
			label, rest, ok := strings.Cut(strings.TrimSpace(line), ":")
			if !ok {
				continue
			}
			v := strings.Fields(rest)
			if len(v) == 0 {
				continue
			}
			switch label {
			case "associated at [boottime]":
				since, _ = time.ParseDuration(v[0])
			case "tx bitrate":
				if len(v) > 1 && v[1] == "MBit/s" {
					r.rate, _ = strconv.ParseFloat(v[0], 64)
				}
			case "signal avg", "tx packets", "tx failed", "inactive time":
				n, err := strconv.Atoi(v[0])
				if err != nil {
					continue
				}
				switch label {
				case "signal avg":
					if n >= -120 && n < 0 {
						r.signal = n
					}
				case "tx packets":
					r.packets = n
				case "tx failed":
					r.failed = n
				case "inactive time":
					active = n >= 0 && n < 60000
				}
			}
		}
		if since > 0 && active {
			if _, duplicate := links[since]; duplicate {
				r = linkReading{packets: -1, failed: -1}
			}
			links[since] = r
		}
	}
	return links
}

func (q *radioQuality) compare(prev, next map[time.Duration]linkReading) {
	for since, r := range next {
		p, ok := prev[since]
		if !ok {
			continue
		}
		if r.signal <= -78 && p.signal <= -78 {
			q.Weak = true
		}
		// MPDU failures and packet counts have different units. Use a
		// volume guard, not a packet loss percentage. A single rate drop
		// from normal rate adaptation must never produce an alarm.
		tx, failed := r.packets-p.packets, r.failed-p.failed
		if p.failed < 0 || p.packets < 0 || tx < 100 || failed < max(8, tx/32) {
			continue
		}
		q.Loss = true
		if r.signal <= -73 && p.signal <= -73 && r.rate > 0 && r.rate*2 <= p.rate {
			q.Weak = true
		}
	}
}

func closeLinks(prev, next map[time.Duration]linkReading, raw string, threshold int, interval bool) bool {
	if len(next) == 0 || len(prev) != len(next) || len(next) != strings.Count(raw, "Station ") {
		return false
	}
	for since, r := range next {
		p, ok := prev[since]
		if !ok || r.signal == 0 || r.signal < threshold || p.signal == 0 || p.signal < threshold ||
			p.packets < 0 || p.failed < 0 || r.failed != p.failed || r.packets < p.packets ||
			(interval && r.packets-p.packets < 20) || !(r.rate > 0 && p.rate > 0 && r.rate*2 >= p.rate) {
			return false
		}
	}
	return true
}
