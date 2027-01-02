package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const accessFile = hostsDir + "/active/access"

// Use the address actually assigned by netifd, including after a LuCI rollback.
// Never bind storage to a wildcard, to the upstream or to a public address.
func lanAddress() string {
	iface, err := net.InterfaceByName("br-lan")
	if err != nil || iface.Flags&net.FlagUp == 0 {
		return ""
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	for _, addr := range addrs {
		if ip, ok := addr.(*net.IPNet); ok && ip.IP.To4() != nil && ip.IP.IsPrivate() {
			return ip.IP.String()
		}
	}
	return ""
}

func writeRecord(file, ip, name string) error {
	if addr := net.ParseIP(ip); addr.To4() == nil || !addr.IsPrivate() || name == "" || localName(name) != name {
		return errors.New("请先确认 LAN 使用私有 IPv4 地址")
	}
	return replace(filepath.Dir(file), file, 0644, func(w io.Writer) error {
		_, err := io.WriteString(w, ip+" "+name+"\n")
		return err
	})
}

func readdress(file, ip string, notify func() error) error {
	old, name := accessRecord(file)
	if ip == "" || name == "" || old == ip {
		return nil
	}
	if err := writeRecord(file, ip, name); err != nil {
		return err
	}
	if err := notify(); err != nil {
		// The clock can retry if the signal failed during a network reload.
		if undo := writeRecord(file, old, name); undo != nil {
			return undo
		}
		return err
	}
	return nil
}

func syncLAN() string {
	ip := lanAddress()
	if err := readdress(accessFile, ip, func() error {
		return command(3, "/bin/ubus", "call", "service", "signal", `{"name":"dnsmasq","signal":1}`)
	}); err != nil {
		clockLog("user.warn", "LAN domain update failed; retrying later")
	}
	return ip
}

var lanLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func localName(raw string) string {
	label := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".lan")
	if !lanLabel.MatchString(label) || label == "localhost" || label == "wpad" || label == "isatap" {
		return ""
	}
	return label + ".lan"
}

func savedName(file string) string {
	_, name := accessRecord(file)
	return name
}

func accessRecord(file string) (string, string) {
	b, err := os.ReadFile(file)
	if err == nil {
		fields := strings.Fields(string(b))
		if len(fields) == 2 && localName(fields[1]) == fields[1] {
			if ip := net.ParseIP(fields[0]); ip.To4() != nil && ip.IsPrivate() {
				return fields[0], fields[1]
			}
		}
	}
	return "", ""
}

func localLookup(name string) ([]net.IP, error) {
	return lookupAt(name, "127.0.0.1:53", 3*time.Second)
}

func lookupAt(name, address string, timeout time.Duration) ([]net.IP, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	r := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	ips, err := r.LookupIP(ctx, "ip4", name+".")
	var failure *net.DNSError
	if errors.As(err, &failure) && failure.IsNotFound {
		return nil, nil
	}
	return ips, err
}

// Keep the alias outside the filter table so disabling or replacing it never
// disables access. Publish only complete records to dnsmasq's addn-hosts.
func changeName(file, lanIP, raw string, lookup func(string) ([]net.IP, error), reload func() error) error {
	name := localName(raw)
	if name == "" {
		return errors.New("请输入 1–63 位英文、数字或连字符，不能以连字符开头或结尾，保留名称不可用")
	}
	check := func(required bool) error {
		ips, err := lookup(name)
		if err != nil || required && len(ips) == 0 {
			return errors.New("本地 DNS 未确认新地址，请检查 DNS 服务")
		}
		for _, ip := range ips {
			if ip.String() != lanIP {
				return errors.New("域名已被其他设备使用，请换一个名称")
			}
		}
		return nil
	}
	if err := check(false); err != nil {
		return err
	}
	old, err := os.ReadFile(file)
	absent := errors.Is(err, os.ErrNotExist)
	if err != nil && !absent {
		return diskErr
	}
	next := lanIP + " " + name + "\n"
	if string(old) == next && check(true) == nil {
		return nil
	}
	write := func(b []byte) error {
		return replace(filepath.Dir(file), file, 0644, func(w io.Writer) error { _, err := w.Write(b); return err })
	}
	if err = writeRecord(file, lanIP, name); err != nil {
		return err
	}
	if err = reload(); err == nil {
		err = check(true)
	}
	if err == nil {
		return nil
	}
	var rollback error
	if absent {
		rollback = os.Remove(file)
	} else {
		rollback = write(old)
	}
	if rollback != nil || reload() != nil {
		return errors.New("域名恢复未确认，请用 LAN 地址登录检查")
	}
	return err
}

func driveHost(host, driveAddr, name string) bool {
	return driveAddr != "" && (host == driveAddr || name != "" && strings.EqualFold(host, name+":8443"))
}
