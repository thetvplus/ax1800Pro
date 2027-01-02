// A loopback-only test fixture for an isolated OpenWrt VM. It does not dial out.
// Run the server on the router and the client in its virtual LAN namespace.
package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

const address = "203.0.113.10:8000"
const marker = "AX1800 virtual LAN"

var dst = []byte{1, 203, 0, 113, 10, 31, 64}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func test(network string) {
	c, e := net.DialTimeout(network, address, 4*time.Second)
	must(e)
	defer c.Close()
	c.SetDeadline(time.Now().Add(8 * time.Second))
	_, e = c.Write([]byte(marker))
	must(e)
	b := make([]byte, len(marker))
	_, e = io.ReadFull(c, b)
	must(e)
	if string(b) != marker {
		panic("wrong reply")
	}
	fmt.Println(network, "verified")
}
func handle(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	b := make([]byte, 256)
	read := func(n int) bool { _, e := io.ReadFull(c, b[:n]); return e == nil }
	if !read(2) || b[0] != 5 || !read(int(b[1])) {
		return
	}
	c.Write([]byte{5, 0})
	if !read(10) || b[0] != 5 || b[3] != 1 {
		return
	}
	switch b[1] {
	case 1:
		if !bytes.Equal(b[3:10], dst) {
			return
		}
		c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
		if read(len(marker)) && string(b[:len(marker)]) == marker {
			c.Write([]byte(marker))
			fmt.Println("TCP CONNECT received")
		}
	case 3:
		s, e := net.ListenPacket("udp4", "127.0.0.1:0")
		if e != nil {
			return
		}
		defer s.Close()
		port := s.LocalAddr().(*net.UDPAddr).Port
		c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, byte(port >> 8), byte(port)})
		s.SetDeadline(time.Now().Add(12 * time.Second))
		n, addr, e := s.ReadFrom(b)
		if e == nil && n == 10+len(marker) && bytes.Equal(b[3:10], dst) && string(b[10:n]) == marker {
			s.WriteTo(b[:n], addr)
			fmt.Println("UDP ASSOCIATE received")
			time.Sleep(time.Second)
		}
	}
}
func main() {
	if len(os.Args) == 2 {
		test(os.Args[1])
		return
	}
	l, e := net.Listen("tcp4", "127.0.0.1:1099")
	must(e)
	defer l.Close()
	for {
		c, e := l.Accept()
		must(e)
		go handle(c)
	}
}
