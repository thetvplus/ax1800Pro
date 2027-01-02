package main

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSubscriptionClientCompatibility(t *testing.T) {
	for _, tc := range []struct {
		agent string
		first int
		next  int
	}{
		{clashAgent, 200, 0}, {clashAgent, 403, 0},
		{hostsAgent, 504, 0},
		{clashAgent, 504, 200}, {clashAgent, 504, 504},
	} {
		req, _ := http.NewRequest("GET", listA, nil)
		calls, status := 0, tc.first
		body, err := download(req, tc.agent, func(r *http.Request) (*http.Response, error) {
			calls++
			if calls > 2 || r.URL.String() != listA || r.Method != "GET" {
				t.Fatal("unexpected request")
			}
			if calls == 1 {
				if r.UserAgent() != tc.agent || tc.agent == clashAgent && !strings.HasPrefix(r.UserAgent(), "clash-verge/") {
					t.Fatal("changed initial client")
				}
			} else {
				if tc.next == 0 || r.UserAgent() != coreAgent {
					t.Fatal("unexpected compatibility retry")
				}
				status = tc.next
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(example))}, nil
		})
		if (calls == 2) != (tc.next != 0) || (err == nil) != (status == 200) || req.UserAgent() != tc.agent {
			t.Fatal(tc, calls, err)
		}
		if (tc.next == 504) != errors.Is(err, subscriptionTimeout) {
			t.Fatal("unexpected timeout classification", tc, err)
		}
		if err == nil {
			body.Close()
		} else if strings.Contains(err.Error(), "PRIVATE") {
			t.Fatal("leaked URL")
		}
	}
}

func TestExpiredActivation(t *testing.T) {
	for _, tc := range []struct {
		body     string
		activate bool
	}{
		{"订阅激活已过期 PRIVATE", true}, {"订阅未激活 PRIVATE", true},
		{"not found PRIVATE", false}, {"地址过期 PRIVATE", false},
		{strings.Repeat("x", 2048) + "激活过期 PRIVATE", false},
	} {
		req, _ := http.NewRequest("GET", listA, nil)
		reader := strings.NewReader(tc.body)
		calls := 0
		_, err := download(req, clashAgent, func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 404, Body: io.NopCloser(reader)}, nil
		})
		if err == nil || calls != 1 || len(tc.body)-reader.Len() > 2048 ||
			strings.Contains(err.Error(), "PRIVATE") || strings.Contains(err.Error(), "激活") != tc.activate {
			t.Fatal("untrusted 404 handling", err)
		}
	}
}

func TestSafeDownloadProblems(t *testing.T) {
	d := t.TempDir()
	s := nodeStore{d, d}
	if err := s.configure(listA, 0); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		err     error
		code    int
		message string
	}{
		{&net.DNSError{Name: listA, Err: "PRIVATE"}, 0, "DNS"},
		{&tls.CertificateVerificationError{Err: errors.New(listA)}, 0, "证书"},
		{os.ErrDeadlineExceeded, 0, "超时"},
		{nil, 403, "403"}, {nil, 429, "429"}, {nil, 404, "404"},
	} {
		fetcher := func(raw string) (io.ReadCloser, error) {
			req, _ := http.NewRequest("GET", raw, nil)
			return download(req, clashAgent, func(*http.Request) (*http.Response, error) {
				if tc.err != nil {
					return nil, &url.Error{Op: "Get", URL: raw, Err: tc.err}
				}
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(raw))}, nil
			})
		}
		_, err := s.refresh(revision(), fetcher, nil)
		if err == nil || !strings.Contains(err.Error(), tc.message) || strings.Contains(string(marshal(s.info())), "PRIVATE") || s.info()["error"] != err.Error() {
			t.Fatal("wrong classification or exposed private data")
		}
	}
}

func TestSubscriptionManual(t *testing.T) {
	d := t.TempDir()
	s := nodeStore{d, d}
	for _, days := range []int{-1, 15} {
		if s.configure(listA, days) == nil {
			t.Fatal("bad interval", days)
		}
	}
	if err := s.configure(listA, 0); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(marshal(s.info())), "PRIVATE") {
		t.Fatal("subscription token exposed")
	}
	st, err := os.Stat(s.file())
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("subscription permissions")
	}
	var downloads, writes int
	fetcher := func(string) (io.ReadCloser, error) {
		downloads++
		return io.NopCloser(strings.NewReader(example)), nil
	}
	commit := func(old, next profile) error {
		writes++
		if !next.valid() || next.Enabled || !next.Plan.Auto {
			t.Fatal("unsafe activation")
		}
		return saveJSON(d+"/current.json", next)
	}
	if _, err := s.refresh("", fetcher, commit); err != nil || downloads != 0 {
		t.Fatal("automatic request in manual mode", err)
	}
	if _, err := s.refresh(revision(), fetcher, commit); err != nil || downloads != 1 || writes != 1 {
		t.Fatal("manual update", err)
	}
	keep := revisionOf(d + "/current.json")
	if _, err := s.refresh(revision(), func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("<html>Please activate</html>")), nil
	}, commit); err == nil || writes != 1 || revisionOf(d+"/current.json") != keep {
		t.Fatal("login page replaced nodes")
	}
	if _, err := s.refresh("", fetcher, commit); err != nil || downloads != 1 {
		t.Fatal("retry in manual mode", err)
	}
	p, err := s.read()
	if err != nil || p.Count != 2 || p.Last == 0 || s.due(p.Last+60*86400) {
		t.Fatal("manual deadline")
	}
	for i := 1; i <= 14; i++ {
		if err = s.configure("", i); err != nil || s.due(p.Last+int64(i)*86400-1) || !s.due(p.Last+int64(i)*86400) {
			t.Fatal("deadline", i, err)
		}
	}
	if err = s.configure(listB, 1); err != nil || !s.due(time.Now().Unix()) {
		t.Fatal("new source", err)
	}
	if _, err = s.refresh("", fetcher, commit); err != nil || downloads != 2 || s.due(time.Now().Unix()) {
		t.Fatal("scheduled update", err)
	}
	if err = s.stop(); err != nil || exists(s.file()) || !exists(d+"/current.json") {
		t.Fatal("removing the link removed nodes")
	}
}

func TestSubscriptionGuards(t *testing.T) {
	d := t.TempDir()
	s := nodeStore{d, d}
	p := sampleProfile(t)
	p.Enabled = true
	if err := saveJSON(d+"/current.json", p); err != nil {
		t.Fatal(err)
	}
	if err := saveJSON(s.file(), nodeSubscription{URL: listA, Days: 1, Count: 20}); err != nil {
		t.Fatal(err)
	}
	commit := func(profile, profile) error { t.Fatal("stale or partial subscription committed"); return nil }
	fetcher := func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(example)), nil }
	if _, err := s.refresh("", fetcher, commit); err == nil || s.due(time.Now().Unix()) {
		t.Fatal("no backoff on abnormal shrink")
	}
	if err := s.configure(listB, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.refresh("", func(raw string) (io.ReadCloser, error) { return nil, errors.New(raw) }, commit); err == nil || strings.Contains(string(marshal(s.info())), listB) {
		t.Fatal("raw download error")
	}
	if _, err := s.refresh(revision(), func(raw string) (io.ReadCloser, error) {
		if err := s.configure("", 0); err != nil {
			t.Fatal(err)
		}
		return fetcher(raw)
	}, commit); err == nil || s.due(time.Now().Unix()+9999999) {
		t.Fatal("request superseded")
	}
}
