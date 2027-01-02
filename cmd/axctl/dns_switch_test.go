package main

import (
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Two loopback HTTP CONNECT exits and one local HTTP/2 DoH server. A live
// query spans the switch. No system DNS, outside network or personal nodes.
func TestMihomoDNSExit(t *testing.T) {
	bin := os.Getenv("TEST_MIHOMO")
	if bin == "" {
		t.Skip("set TEST_MIHOMO")
	}
	started, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var queries atomic.Int32
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("dns"))
		if err != nil || len(q) < 18 || r.ProtoMajor != 2 {
			http.Error(w, "invalid query", 400)
			return
		}
		if queries.Add(1) == 2 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		// The local controller asks a single A question without EDNS.
		q[2], q[3], q[7] = 0x81, 0x80, 1
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(append(q, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 203, 0, 113, 19))
	}))
	up.EnableHTTP2 = true
	up.StartTLS()
	defer up.Close()
	defer resume()
	dir := t.TempDir()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: up.Certificate().Raw})
	if err := save(dir+"/ca.pem", cert); err != nil {
		t.Fatal(err)
	}

	p := profile{Plan: single(0)}
	var dials [2]atomic.Int32
	for i := range dials {
		exit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "CONNECT" || r.Host != up.Listener.Addr().String() {
				w.WriteHeader(403)
				return
			}
			dst, err := net.DialTimeout("tcp", up.Listener.Addr().String(), time.Second)
			if err != nil {
				w.WriteHeader(502)
				return
			}
			defer dst.Close()
			src, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer src.Close()
			dials[i].Add(1)
			src.SetDeadline(time.Now().Add(12 * time.Second))
			dst.SetDeadline(time.Now().Add(12 * time.Second))
			fmt.Fprint(src, "HTTP/1.1 200 Connection established\r\n\r\n")
			go io.Copy(dst, src)
			io.Copy(src, dst)
		}))
		defer exit.Close()
		p.Nodes = append(p.Nodes, node{"type": "http", "server": "127.0.0.1", "port": exit.Listener.Addr().(*net.TCPAddr).Port})
	}
	p.Plan.Order = []int{0, 1}
	p.Routes.Mode = "global"
	c := config(p)
	delete(c, "tproxy-port")
	c["dns"] = node{"enable": true, "nameserver": []string{up.URL + "/dns-query#AX-OUT"}, "default-nameserver": []string{"127.0.0.1"}}
	if err := save(dir+"/config.yaml", marshal(c)); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-d", dir)
	cmd.Env = append(os.Environ(), "SSL_CERT_FILE="+dir+"/ca.pem")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	client := localAPI(dir + "/control.sock")
	defer client.client.CloseIdleConnections()
	if !waitFor(func() bool { return client.active() == 0 }, 5*time.Second) {
		t.Fatal("controller unavailable")
	}
	lookup := func(i int) bool {
		var res struct{ Answer []struct{ Data string } }
		return client.call("GET", "/dns/query?name=site"+strconv.Itoa(i)+".example.org&type=A", nil, &res) && len(res.Answer) == 1 && res.Answer[0].Data == "203.0.113.19"
	}
	if !lookup(1) {
		t.Fatal("first lookup failed")
	}
	result := make(chan bool, 1)
	go func() { result <- lookup(2) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight lookup missing")
	}
	if !client.selectIndex(1) || !lookup(3) || dials[1].Load() != 1 {
		t.Fatal("new lookup did not use the new exit")
	}
	resume()
	if !<-result {
		t.Fatal("interrupted previous request")
	}
	if !lookup(1) || !client.selectIndex(1) || !lookup(4) || queries.Load() != 4 || dials[0].Load() != 1 || dials[1].Load() != 1 {
		t.Fatalf("cache or connection reuse failed: requests=%d dials=%d,%d", queries.Load(), dials[0].Load(), dials[1].Load())
	}
}
