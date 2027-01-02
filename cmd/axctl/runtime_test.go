package main

import (
	"os"
	"testing"
)

func TestProxySocketReadiness(t *testing.T) {
	d := t.TempDir()
	put := func(name, rows string) {
		t.Helper()
		if err := os.WriteFile(d+"/"+name, []byte("sl local_address rem_address st\n"+rows), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const dns = "0: 0100007F:041D 00000000:0000 "
	const transparent = "1: 00000000000000000000000000000000:1ED7 00000000000000000000000000000000:0000 "
	const connected = "2: 0100007F:9999 0100007F:041D 01\n"
	if proxySockets(d) != 0 {
		t.Fatal("empty socket table")
	}
	put("tcp", dns+"0A\n"+connected)
	put("tcp6", transparent+"0A\n")
	put("udp", dns+"07\n"+connected)
	put("udp6", transparent+"01\n")
	if proxySockets(d) == proxyAll {
		t.Fatal("partial proxy reported ready")
	}
	put("udp6", transparent+"07\n")
	if proxySockets(d) != proxyAll {
		t.Fatal("TCP and UDP listeners not recognised")
	}
	put("tcp", dns+"06\n")
	if proxySockets(d) == proxyAll {
		t.Fatal("TIME_WAIT reported as listening")
	}
	put("tcp6", "")
	put("udp", "malformed\n"+connected)
	put("udp6", "")
	if proxySockets(d) != 0 {
		t.Fatal("remote port counted as local listener")
	}
	put("udp", dns+"07\n")
	if proxySockets(d) == 0 {
		t.Fatal("ignored remaining UDP listener on stop")
	}
	put("tcp", "0: 0102A8C0:20FB 00000000:0000 0A\n")
	if sockets(d, driveTCP, lanIP) != driveTCP {
		t.Fatal("drive TCP listener not detected")
	}
	if sockets(d, driveTCP, "192.168.33.1") != 0 || sockets(d, driveTCP, "") != 0 {
		t.Fatal("old LAN listener reported ready")
	}
	put("tcp", "0: 0121A8C0:20FB 00000000:0000 0A\n")
	if sockets(d, driveTCP, "192.168.33.1") != driveTCP {
		t.Fatal("new listener missing")
	}
}
