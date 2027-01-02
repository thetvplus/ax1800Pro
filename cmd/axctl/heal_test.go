package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHealthCooldown(t *testing.T) {
	var c localCheck
	base := time.Unix(1800000000, 0)
	var actions []int
	checks := 0
	tick := func(sec int, fault string, success bool) {
		c.tick(base.Add(time.Duration(sec)*time.Second), 3*time.Minute, func() string { checks++; return fault }, func(reason string) bool {
			if reason == "" || reason != fault {
				t.Fatal("wrong repair")
			}
			actions = append(actions, sec)
			return success
		})
	}
	for sec := range 3600 {
		tick(sec, "", false)
	}
	if checks != 20 || len(actions) != 0 {
		t.Fatalf("healthy wakeups caused %d checks", checks)
	}
	tick(3600, "gone", false)
	tick(3660, "", false)
	tick(3840, "a", false)
	tick(3900, "b", false)
	for sec := 3901; sec <= 5000; sec++ {
		tick(sec, "b", sec >= 4700)
	}
	if !slices.Equal(actions, []int{3960, 4020, 4140, 4380, 4860}) {
		t.Fatalf("wrong backoff %v", actions)
	}
	tick(5040, "", false)
	if c.fault != "" || !c.retry.next.IsZero() {
		t.Fatal("recovery did not reset retry")
	}
}

func TestLostDHCPDefault(t *testing.T) {
	const wan = `{"device":"wan","l3_device":"wan","proto":"dhcp","up":true,"pending":false,"autostart":true,"available":true,"metric":5,"route":[{"target":"0.0.0.0","mask":0,"nexthop":"192.0.2.1"}]}`
	const backup = "Iface Destination Gateway Flags RefCnt Use Metric Mask\nphy0-sta0 00000000 010200C0 0003 0 0 10 00000000\n"
	const both = backup + "wan 00000000 010200C0 0003 0 0 5 00000000\n"
	if !badLease([]byte(wan), backup, "") || badLease([]byte(wan), both, "") || badLease([]byte(wan), "", "") {
		t.Fatal("wrong kernel state")
	}
	const incomplete = "192.0.2.1 0x1 0x0 00:00:00:00:00:00 * wan\n"
	if suspectGateway(both, incomplete) != "192.0.2.1" || suspectGateway(both, "") != "" ||
		suspectGateway(both, strings.Replace(incomplete, "0x0", "0x2", 1)) != "" ||
		!badLease([]byte(wan), both, "192.0.2.1") || badLease([]byte(wan), both, "192.0.2.2") ||
		badLease([]byte(wan), both+both, "192.0.2.1") {
		t.Fatal("wrong neighbour state")
	}
	for _, patch := range [][2]string{
		{"dhcp", "static"}, {"dhcp", "pppoe"}, {"wan", "wan.1"}, {`"pending":false`, `"pending":true`},
		{`"autostart":true`, `"autostart":false`}, {`"up":true`, `"up":false`}, {`"metric":5`, `"metric":10`},
		{`"mask":0`, `"mask":24`}, {`"mask":0`, `"mask":0,"table":90`}, {"192.0.2.1", "0.0.0.0"},
	} {
		if badLease([]byte(strings.Replace(wan, patch[0], patch[1], 1)), backup, "") {
			t.Errorf("should ignore %s", patch[1])
		}
	}
}

func TestRadioHoldDown(t *testing.T) {
	now := time.Now()
	var s travelState
	s.fellBack(now)
	if s.hold != 0 {
		t.Fatal("first cable change delayed")
	}
	for _, want := range []time.Duration{1, 2, 4, 8, 10, 10} {
		s.last = now
		now = now.Add(20 * time.Second)
		s.fellBack(now)
		if s.promoteAfter.Sub(now) != want*time.Minute {
			t.Fatal("cable flaps did not back off")
		}
	}
	s.fellBack(now.Add(16 * time.Minute))
	if s.hold != 0 {
		t.Fatal("stable link did not reset cooldown")
	}
}

func TestManagedRecovery(t *testing.T) {
	const ap = `{"radio0":{"autostart":true,"up":false,"pending":false,"disabled":false,"retry_setup_failed":true}}`
	if !failedAP([]byte(ap), "radio0") || failedAP([]byte(ap), "radio1") {
		t.Fatal("wrong target AP")
	}
	for _, key := range []string{"disabled", "up", "pending", "retry_setup_failed", "autostart"} {
		from, to := "false", "true"
		if key == "autostart" || key == "retry_setup_failed" {
			from, to = to, from
		}
		raw := strings.Replace(ap, key+`":`+from, key+`":`+to, 1)
		if failedAP([]byte(raw), "radio0") {
			t.Fatal("would disturb AP", key)
		}
	}
	const resolver = `{"values":{"d":{".type":"dnsmasq","port":"53"}}}`
	if !managedResolver([]byte(resolver)) {
		t.Fatal("missed standard resolver")
	}
	for _, change := range []string{`"port":"0"`, `"nohosts":"1"`, `"interface":["lan"]`, `"disabled":"1"`, `"port":"5353"`, `"port":"53"},"second":{".type":"dnsmasq"`} {
		if managedResolver([]byte(strings.Replace(resolver, `"port":"53"`, change, 1))) {
			t.Fatalf("would change custom DNS %s", change)
		}
	}
}

func TestStartupDNSCooldown(t *testing.T) {
	var g stableRoute
	now := time.Now()
	calls := 0
	test := func(link string, sec int) bool {
		return g.bootReady(now.Add(time.Duration(sec)*time.Second), link, true, true, func() bool { calls++; return link == "b" })
	}
	if test("a", 0) || test("a", 5) || test("a", 10) || test("a", 15) || calls != 1 {
		t.Fatal("repeated startup DNS requests")
	}
	if test("b", 16) || !test("b", 21) || calls != 3 {
		t.Fatal("new route could not recover")
	}
}

func TestPendingDNSCooldown(t *testing.T) {
	p := sampleProfile(t)
	p.Enabled = true
	path := t.TempDir() + "/current.json"
	if err := saveJSON(path, p); err != nil {
		t.Fatal(err)
	}
	var c proxyClock
	now := time.Now()
	act := func(sec int, open bool) bool {
		_, change := c.nextProxy(path, now.Add(time.Duration(sec)*time.Second), open, true, false, true)
		return change
	}
	if !act(0, true) || act(5, true) || !act(60, true) || act(125, true) || !act(126, false) {
		t.Fatal("pending DNS loop or delayed scheduled stop")
	}
}
