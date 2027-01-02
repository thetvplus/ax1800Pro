package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"time"
)

func command(sec int, bin string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(sec)*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, bin, args...)
	c.Env = append(os.Environ(), "GOMEMLIMIT=64MiB", "GOMAXPROCS=2", "GOGC=55")
	return c.Run()
}

func check(p profile) error {
	if !p.valid() {
		return errors.New("缺少有效代理配置")
	}
	// Validate in a separate directory so the active cache is never locked.
	dir, e := os.MkdirTemp(run, "check-")
	if e != nil {
		return diskErr
	}
	defer os.RemoveAll(dir)
	if e = prepare(dir, assets, p); e != nil {
		return e
	}
	if command(9, core, "-t", "-d", dir) != nil {
		return errors.New("Mihomo 校验失败，原配置未变")
	}
	return nil
}

// Read the kernel tables passively: connecting to TProxy would itself
// count as a failed client connection. Ignore connected UDP sockets and
// remote ports (dnsmasq may already be trying to contact 127.0.0.1:1053).
const (
	dnsTCP = 1 << iota
	proxyTCP
	dnsUDP
	proxyUDP
	driveTCP
	proxyAll = dnsTCP | proxyTCP | dnsUDP | proxyUDP
)

// Stop after the state column. Busy routers may have thousands of rows.
func boundPort(row []byte, state string) int {
	var local []byte
	column := 0
	for field := range bytes.FieldsSeq(row) {
		switch column {
		case 1:
			local = field
		case 3:
			if string(field) != state {
				return 0
			}
			_, hex, ok := bytes.Cut(local, []byte(":"))
			if !ok {
				return 0
			}
			port, err := strconv.ParseUint(string(hex), 16, 16)
			if err != nil {
				return 0
			}
			return int(port)
		}
		column++
	}
	return 0
}

func sockets(dir string, want int, driveIP string) int {
	var found int
	var drivePrefix string
	var buf [4096]byte
	if want&driveTCP != 0 {
		if ip := net.ParseIP(driveIP).To4(); ip != nil {
			drivePrefix = fmt.Sprintf("%08X:", binary.NativeEndian.Uint32(ip))
		}
	}
	for _, table := range []struct {
		file, state       string
		dns, proxy, drive int
	}{
		{"tcp", "0A", dnsTCP, proxyTCP, driveTCP},
		{"tcp6", "0A", dnsTCP, proxyTCP, driveTCP},
		{"udp", "07", dnsUDP, proxyUDP, 0},
		{"udp6", "07", dnsUDP, proxyUDP, 0},
	} {
		needed := want & (table.dns | table.proxy | table.drive)
		if needed&^found == 0 {
			continue
		}
		f, err := os.Open(dir + "/" + table.file)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(buf[:], bufio.MaxScanTokenSize)
		for sc.Scan() {
			switch boundPort(sc.Bytes(), table.state) {
			case 1053:
				found |= table.dns
			case 7895:
				found |= table.proxy
			case drivePort:
				if drivePrefix != "" && bytes.HasPrefix(bytes.Fields(sc.Bytes())[1], []byte(drivePrefix)) {
					found |= table.drive
				}
			}
			// No UDP listener can be found in the TCP table. Skip the
			// potentially long tail of established sockets once complete.
			if found&needed == needed {
				break
			}
		}
		f.Close()
	}
	return found & want
}

func proxySockets(dir string) int     { return sockets(dir, proxyAll, "") }
func ready() bool                     { return proxySockets("/proc/net") == proxyAll }
func driveListening() bool            { return driveListeningAt(lanAddress()) }
func driveListeningAt(ip string) bool { return ip != "" && sockets("/proc/net", driveTCP, ip) != 0 }

func waitFor(fn func() bool, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return false
}

const pendingDNS = run + "/pending-dns"
const runtimeConfig = run + "/config.yaml"

func dnsPending() bool {
	return exists(pendingDNS) || exists(runtimeConfig) != exists(dns)
}

func setForwarding(enabled bool) error {
	if enabled {
		return save(dns, []byte("no-resolv\nserver=127.0.0.1#1053\n"))
	}
	if err := os.Remove(dns); err != nil && !os.IsNotExist(err) {
		return diskErr
	}
	return nil
}

func prepareRuntime(p profile) error {
	if p.Enabled && len(p.plan().Order) > 1 {
		if e := saveJSON(watchPath, p.plan()); e != nil {
			return e
		}
	} else {
		os.Remove(watchPath)
	}
	if p.Enabled {
		if command(5, route, "up") != nil {
			return errors.New("透明代理未就绪，检查 nftables 和策略路由")
		}
		if e := prepare(run, assets, p); e != nil {
			return e
		}
	} else if err := os.Remove(runtimeConfig); err != nil && !os.IsNotExist(err) {
		return diskErr
	}
	return setForwarding(p.Enabled)
}

func apply(p profile) error {
	if err := prepareRuntime(p); err != nil {
		return err
	}
	if command(6, service, "stop") != nil && ready() {
		return errors.New("旧代理进程停止失败")
	}
	if !waitFor(func() bool { return proxySockets("/proc/net") == 0 }, 4*time.Second) {
		return errors.New("本地代理端口仍被占用")
	}
	// Only a reconfiguration may change what the AX-n aliases refer to.
	// A procd respawn does not come through here, so retains its selection.
	for _, path := range []string{statsPath, run + "/cache.db"} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return diskErr
		}
	}
	if p.Enabled {
		if command(5, service, "start") != nil || !waitFor(ready, 9*time.Second) {
			return errors.New("代理启动失败")
		}
	} else if command(5, route, "down") != nil {
		return errors.New("代理路由清理失败")
	} else if err := os.Remove(startupWait); err != nil && !os.IsNotExist(err) {
		return diskErr
	}
	return nil
}

// Wait for a real local A response. An open socket alone does not mean that
// dnsmasq finished loading a large hosts table after SIGHUP.
func dnsReady() bool {
	c, e := net.DialTimeout("udp4", "127.0.0.1:53", time.Second)
	if e != nil {
		return false
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(850 * time.Millisecond))
	q := []byte{0x18, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 9, 'l', 'o', 'c', 'a', 'l', 'h', 'o', 's', 't', 0, 0, 1, 0, 1}
	if _, e = c.Write(q); e != nil {
		return false
	}
	var answer [512]byte
	n, e := c.Read(answer[:])
	return e == nil && n >= 12 && answer[0] == 0x18 && answer[1] == 1 && answer[2]&0x80 != 0 && answer[3]&15 == 0 && answer[7] > 0
}
func restartDNS() error {
	// A busy system can spend more than eight seconds in the init script
	// between stopping dnsmasq and starting it again. Keep the total bounded.
	const init = "/etc/init.d/dnsmasq"
	if err := command(24, init, "restart"); err != nil {
		// A timeout may have interrupted the script after stop. Request a
		// start without stopping another instance or claiming a clean restart.
		if dnsReady() || command(16, init, "start") != nil {
			return errors.New("DNS 服务重启失败")
		}
	}
	if !waitFor(dnsReady, 42*time.Second) {
		return errors.New("DNS 服务启动失败")
	}
	return nil
}
func reloadDNS() error {
	// Only the contents of the existing addn-hosts directory changed. Ask
	// procd to signal the live daemon without rebuilding DHCP configuration.
	// Never signal an instance that is still setting up its jail.
	if !waitFor(dnsReady, 4*time.Second) {
		return restartDNS()
	}
	if command(4, "/bin/ubus", "call", "service", "signal", `{"name":"dnsmasq","signal":1}`) != nil {
		return errors.New("DNS 重载请求失败")
	}
	// procd acknowledges signal delivery before dnsmasq handles SIGHUP.
	time.Sleep(100 * time.Millisecond)
	if !waitFor(dnsReady, 42*time.Second) {
		return errors.New("DNS 重载失败")
	}
	return nil
}

// Remap logical priorities onto existing selector members. A removed
// standby can finish existing connections, but cannot be probed or selected.
func hotOrder(old, next profile, prior watchPlan, active int) (watchPlan, []int, bool) {
	x, y := old.plan(), next.plan()
	if !old.Enabled || !next.Enabled || y.Auto || !sameRouting(old, next) ||
		len(x.Order) < 2 || len(x.Order) != len(prior.Order) || !prior.validAliases() ||
		active < 0 || active >= len(x.Order) {
		return watchPlan{}, nil, false
	}
	w := watchPlan{plan: y}
	var slots []int
	for _, index := range y.Order {
		key := exitID(next.Nodes[index])
		i := slices.IndexFunc(x.Order, func(j int) bool { return old.Nodes[j]["name"] == next.Nodes[index]["name"] })
		if i < 0 || len(key) == 0 || !bytes.Equal(exitID(old.Nodes[x.Order[i]]), key) {
			return watchPlan{}, nil, false
		}
		slots = append(slots, i)
		if len(prior.Aliases) > 0 {
			i = prior.Aliases[i]
		}
		w.Aliases = append(w.Aliases, i)
	}
	return w, slots, slices.Contains(slots, active)
}

func reorderLast(last sample, slots []int) sample {
	if last.When == 0 || len(last.Slots) != 0 {
		return sample{}
	}
	d := make([]int, len(slots))
	for k, i := range slots {
		if i < 0 || i >= len(last.Delay) {
			return sample{}
		}
		d[k] = last.Delay[i]
	}
	last.Delay = d
	last.Choice = slices.Index(slots, last.Choice)
	return last
}

func publishWatch(path string, w watchPlan) error {
	if len(w.Order) > 1 {
		if err := saveJSON(path, w); err != nil {
			return unchangedRuntime{err}
		}
	} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return unchangedRuntime{diskErr}
	}
	return nil
}

func reloadWatch(w watchPlan) error {
	if err := publishWatch(watchPath, w); err != nil {
		return err
	}
	if command(6, service, "reload") != nil {
		return errors.New("探测计划更新失败")
	}
	return nil
}

func activate(old, next profile) error {
	waiting := exists(startupWait)
	if waiting && next.Enabled {
		return nil
	}
	was := exists(runtimeConfig)
	next = scheduled(next)
	refresh := was != next.Enabled || dnsPending()
	if refresh && !exists(pendingDNS) {
		if e := save(pendingDNS, []byte("1")); e != nil {
			return e
		}
	}
	var prior watchPlan
	active := -1
	if was && old.Enabled && next.Enabled {
		prior, active = activePlan(old.plan())
		if active >= 0 && active < len(old.plan().Order) {
			rememberExit(old.Nodes[old.plan().Order[active]], true)
		}
	}
	hot, slots, keep := hotOrder(old, next, prior, active)
	switch {
	case !was && !waiting && !next.Enabled && !refresh && !ready():
		return nil
	case was && next.Enabled && sameForwarding(old, next) && (!next.plan().Auto || len(prior.Aliases) == 0) && ready():
		if refresh {
			if err := setForwarding(true); err != nil {
				return err
			}
		}
		if !sameRuntime(old, next) {
			// procd tracks this file for the monitor instance only. Keep
			// the active TCP sessions, DNS process and last probe intact.
			prior.plan = next.plan()
			if err := reloadWatch(prior); err != nil {
				return err
			}
		}
	case was && !refresh && keep && ready():
		last := reorderLast(lastCheck(old.plan()), slots)
		if err := reloadWatch(hot); err != nil {
			return err
		}
		// The configuration lock still blocks selection. A missing result
		// is safer than showing old delays under the new priorities.
		if len(slots) == 1 || last.When == 0 || saveJSON(statsPath, last) != nil {
			_ = os.Remove(statsPath)
		}
	default:
		if e := apply(next); e != nil {
			return e
		}
	}
	if refresh {
		if e := restartDNS(); e != nil {
			return e
		}
		if e := os.Remove(pendingDNS); e != nil && !os.IsNotExist(e) {
			return diskErr
		}
	}
	return nil
}
