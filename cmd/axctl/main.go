package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	data     = "/etc/axgate"
	run      = "/tmp/axgate"
	current  = data + "/current.json"
	previous = data + "/previous.json"
	assets   = "/usr/share/axgate"
	core     = "/usr/bin/mihomo"
	service  = "/etc/init.d/axgate"
	route    = "/usr/libexec/ax-route"
	dns      = "/tmp/axdns/forward.conf"
)

type limits struct{ Hosts, Heap, Sources, SourceKiB, BatchMiB, Probes int }

func forMemory(mib int) limits {
	l := limits{Hosts: 500000, Heap: 64, Sources: maxFeeds, SourceKiB: maxSourceBytes >> 10, BatchMiB: maxBatchBytes >> 20, Probes: probeBudget}
	if mib >= 640 {
		l.Hosts, l.Heap = 800000, 96
	}
	return l
}
func capacity() limits { total, _ := memorySnapshot(); return forMemory(total) }
func available() int   { _, free := memorySnapshot(); return free }
func memorySnapshot() (total, free int) {
	m, _ := os.ReadFile("/proc/meminfo")
	for line := range strings.Lines(string(m)) {
		key, value, _ := strings.Cut(line, ":")
		if key != "MemTotal" && key != "MemAvailable" {
			continue
		}
		k, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "kB")))
		if err != nil || k <= 0 {
			continue
		}
		if key == "MemTotal" {
			total = k / 1024
		} else {
			free = k / 1024
		}
		if total > 0 && free > 0 {
			break
		}
	}
	return
}
func status(p profile) node {
	running := ready()
	s := policy()
	now := time.Now()
	names := make([]string, 0, len(p.Nodes))
	total, free := memorySnapshot()
	lan := lanAddress()
	unverified := 0
	for _, n := range p.Nodes {
		names = append(names, fmt.Sprint(n["name"]))
		if fmt.Sprint(n["skip-cert-verify"]) == "true" {
			unverified++
		}
	}
	if p.Routes.Mode == "" {
		p.Routes.Mode = "cn"
	}
	return node{
		"wired":      wiredView(),
		"wifiPortal": wifiView(),
		"radio":      radioView(),
		"powerMode":  powerMode(),
		"startup":    startupMode(startupFile), "starting": exists(startupWait),
		"domain": savedName(accessFile), "lan": lan,
		"revision": revision(), "subscription": subscriptions.info(), "feeds": feeds.info(), "hosts": hostStatus(hostsDir),
		"schedule": s, "clock": scheduleStatus(s, now), "drive": driveStatus(lan), "paused": p.Enabled && !s.Proxy.active(now),
		"watch": watchInfo(p, running), "routes": p.Routes, "defaults": defaults,
		"dns": p.DNS, "dnsDefaults": node{"Direct": defaultDirect, "DirectHTTPS": defaultDirectHTTPS, "Proxy": defaultProxy},
		"nodes": names, "unverified": unverified, "selected": p.Selected, "enabled": p.Enabled, "running": running, "dnsPending": dnsPending(),
		"backup": exists(previous), "invalid": len(p.Nodes) == 0 && exists(current),
		"mem": free, "total": total, "limits": forMemory(total),
	}
}
func execute(input io.Reader) (node, error) {
	reader := bufio.NewReaderSize(input, 32768)
	line, e := reader.ReadSlice('\n')
	var r request
	if e != nil || len(line) > 24576 || json.Unmarshal(line, &r) != nil {
		return nil, errors.New("请求格式错误")
	}
	skipped := 0
	var taskErr error
	if r.Op == "nodes-now" {
		if r.Revision == "" {
			return nil, staleErr
		}
		skipped, taskErr = refreshSubscription(r.Revision)
	} else if r.Op == "probe" {
		taskErr = probe("手动", r.Revision)
	}
	var staged importData
	hosts := r.Op == "replace" || r.Op == "merge" || r.Op == "hosts-check"
	if hosts || r.Op == "import" || r.Op == "route-custom" {
		// Serialize large imports separately. Never hold the configuration
		// lock across a download, a streaming upload or a Hosts sort.
		job, err := tryLock(run + "/import.lock")
		if err != nil {
			return nil, err
		}
		defer job.Close()
		version := revision()
		if r.Revision != "" && r.Revision != version {
			return nil, staleErr
		}
		if hosts {
			if r.Op != "hosts-check" && exists(feeds.file()) && (r.Plan != "base" || r.Revision == "") {
				return nil, errors.New("已有订阅，请刷新页面确认本地规则的合并方式")
			}
			guard, err := tryLock(run + "/feed.lock")
			if err != nil {
				return nil, errors.New("订阅正在更新，请完成后重试")
			}
			defer guard.Close()
		}
		r.Revision = version
		if hosts && available() < 144 {
			return nil, errors.New("可用内存低于 144 MiB，已取消导入")
		}
		start := time.Now()
		staged, err = r.readImport(reader)
		if err != nil {
			return nil, err
		}
		if r.Op == "hosts-check" {
			return node{"stats": staged.stats, "elapsed": time.Since(start).Milliseconds()}, nil
		}
	}
	f, e := tryLock(run + "/lock")
	if e != nil {
		if r.Op == "status" && errors.Is(e, busyErr) {
			p, _ := load(current)
			out := status(p)
			delete(out, "revision")
			return out, errors.New("配置应用中，稍后刷新状态")
		}
		return nil, e
	}
	defer f.Close()
	if r.Op != "status" && r.Op != "nodes-now" && r.Revision != "" && r.Revision != revision() {
		return nil, staleErr
	}
	old, loadErr := load(current)
	if r.Op == "nodes-now" || r.Op == "probe" {
		out := status(old)
		out["skipped"] = skipped
		return out, taskErr
	}
	if r.Op == "status" {
		return status(old), loadErr
	}
	if r.Op == "wifi-power" || r.Op == "wifi-power-keep" || r.Op == "wifi-power-cancel" {
		if r.Revision == "" {
			return nil, staleErr
		}
		err := changePower(r.Op, r.Plan)
		return status(old), err
	}
	if r.Op == "wired-home" || r.Op == "wired-forget" || r.Op == "wired-login" || r.Op == "wired-end" || r.Op == "wifi-login" || r.Op == "wifi-end" {
		if r.Revision == "" {
			return nil, staleErr
		}
		err := syncWired(r.Op, r.Plan, r.Peer)
		return status(old), err
	}
	if r.Op == "proxy-startup" {
		if r.Revision == "" {
			return nil, staleErr
		}
		err := saveStartup(startupFile, r.Plan)
		return status(old), err
	}
	if r.Op == "hosts-custom" || r.Op == "hosts-save" || r.Op == "hosts-clear" {
		if r.Revision == "" {
			return nil, staleErr
		}
		if r.Op == "hosts-custom" {
			o, err := hostStatus(hostsDir).custom()
			return node{"rules": strings.Join(o.lines(), "\n")}, err
		}
		if r.Op == "hosts-clear" {
			e = feeds.clearHosts(reloadDNS)
		} else {
			e = feeds.saveCustom(reader, reloadDNS)
		}
		return status(old), e
	}
	if r.Op == "feeds-links" {
		if r.Revision == "" {
			return nil, staleErr
		}
		return feeds.links(r.Index)
	}
	if r.Op == "nodes-save" || r.Op == "nodes-stop" {
		err := changeSubscription(r)
		return status(old), err
	}
	if r.Op == "feeds-save" || r.Op == "feeds-stop" || r.Op == "feeds-now" {
		err := updateFeeds(r, reader)
		return status(old), err
	}
	if r.Op == "schedule" {
		e := saveSchedule(r.Plan)
		return status(old), e
	}
	if r.Op == "local-domain" {
		if r.Revision == "" {
			return nil, staleErr
		}
		e := changeName(accessFile, lanAddress(), r.Plan, localLookup, reloadDNS)
		return status(old), e
	}
	if r.Op == "drive-password" {
		if r.Revision == "" {
			return nil, staleErr
		}
		e := resetPassword(reader)
		return status(old), e
	}
	if r.Op == "drive-mount" {
		e := mountDrive(false)
		if e == nil && exists(driveKey) {
			e = command(6, "/etc/init.d/axclock", "restart")
		}
		return status(old), e
	}
	if r.Op == "drive-on" || r.Op == "drive-off" {
		key, e := setDrive(r.Op == "drive-on")
		out := status(old)
		if key != "" {
			out["drivePassword"] = key
		}
		return out, e
	}
	next := old
	if loadErr != nil && !hosts && r.Op != "hosts-on" && r.Op != "hosts-off" && r.Op != "off" {
		if r.Op != "restore" && r.Op != "import" {
			return status(old), loadErr
		}
		if exists(runtimeConfig) || exists(dns) || ready() {
			return status(old), errors.New("当前配置损坏，先停用代理再回滚或导入")
		}
	}
	switch r.Op {
	case "hosts-on", "hosts-off":
		e = toggleHosts(hostsDir, r.Op == "hosts-on", reloadDNS)
		return status(old), e
	case "merge", "replace":
		if available() < 80 {
			return status(old), errors.New("可用内存低于 80 MiB，保留原表")
		}
		stats, e := feeds.installImport(staged, reloadDNS)
		out := status(old)
		out["stats"] = stats
		return out, e
	case "import":
		next, skipped, e = importProfile(old, staged.yaml)
		if e != nil {
			return status(old), e
		}
	case "dns-save":
		if r.Revision == "" {
			return nil, staleErr
		}
		if len(old.Nodes) == 0 {
			return nil, errors.New("请先导入代理节点")
		}
		next.DNS, e = parseDNS(r.Plan)
		if e != nil {
			return nil, e
		}
	case "route-cn", "route-global", "route-imported", "route-custom":
		next.Routes.Mode = strings.TrimPrefix(r.Op, "route-")
		if r.Op == "route-custom" {
			next.Routes.Custom = staged.rules
		}
		if len(next.Routes.active()) == 0 {
			return status(old), errors.New("订阅无可用分流规则")
		}
	case "restore":
		next, e = load(previous)
		if e != nil {
			return status(old), e
		}
		next.Enabled = old.Enabled
	case "on":
		a := old.plan()
		if r.Index != nil && r.Plan == "" {
			a = single(*r.Index)
		}
		if r.Plan != "" {
			// The config revision doesn't change during failover. Check
			// the exit the user saw before accepting a list replacement.
			if r.Index != nil {
				_, i := activePlan(a)
				if i < 0 || a.Order[i] != *r.Index {
					return status(old), staleErr
				}
			}
			a = single(0)
			a.Order = nil
			if !strings.HasPrefix(strings.TrimSpace(r.Plan), "{") || json.Unmarshal([]byte(r.Plan), &a) != nil {
				return status(old), errors.New("探测参数无效")
			}
			if a.Auto {
				a.usePool(old)
			}
		}
		if !a.valid(len(old.Nodes)) {
			return status(old), errors.New("检查候选节点、探测窗口、间隔和阈值")
		}
		next.Plan = a
		next.Selected = a.Order[0]
		next.Enabled = true
	case "off":
		next.Enabled = false
		if !old.Enabled {
			if loadErr != nil || exists(runtimeConfig) || exists(startupWait) || dnsPending() || ready() {
				if e = apply(next); e == nil {
					e = restartDNS()
				}
				if e == nil {
					os.Remove(pendingDNS)
					if loadErr != nil && os.Rename(current, data+"/damaged.json") != nil {
						e = diskErr
					}
				}
			}
			return status(next), e
		}
	default:
		return status(old), errors.New("未知操作")
	}
	if err := commitProfile(old, next, r.Op == "off"); err != nil {
		return status(old), err
	}
	out := status(next)
	out["skipped"] = skipped
	return out, nil
}

func commitProfile(old, next profile, stop bool) error {
	if sameProfile(old, next) {
		want := scheduled(next).Enabled
		if dnsPending() || want != exists(runtimeConfig) || want != ready() {
			return activate(old, next)
		}
		return nil
	}
	if !stop && (len(old.Nodes) == 0 || !sameForwarding(old, next) || !next.Enabled) {
		if available() < 64 {
			return errors.New("可用内存低于 64 MiB，已取消代理变更")
		}
		if err := check(next); err != nil {
			return err
		}
	}
	if next.DNS != old.DNS && next.Enabled && next.DNS != (dnsPlan{}) {
		return update(old, next, data, func(from, to profile) error {
			if e := activate(from, to); e != nil {
				return e
			}
			if to.DNS == next.DNS && exists(runtimeConfig) {
				return verifyResolvers()
			}
			return nil
		})
	}
	return update(old, next, data, activate)
}

func main() {
	syscall.Umask(0077)
	for _, d := range []string{data, run, "/tmp/axdns", hostsDir + "/active"} {
		if os.MkdirAll(d, 0700) != nil {
			os.Exit(1)
		}
	}
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case "wired-reset", "wired-check", "wifi-reset":
			if syncWired(os.Args[1], "", "") != nil {
				os.Exit(1)
			}
			return
		case "bind-drive", "mount-drive":
			if err := mountDrive(os.Args[1] == "bind-drive"); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		case "nodes":
			syscall.Setpriority(syscall.PRIO_PROCESS, 0, 10)
			if _, err := refreshSubscription(""); err != nil {
				os.Exit(1)
			}
			return
		case "feeds":
			if runFeeds() != nil {
				os.Exit(1)
			}
			return
		case "lan":
			if f, e := tryLock(run + "/lock"); e == nil {
				defer f.Close()
				lan := syncLAN()
				if exists(run+"/drive.pid") && lan != "" && !driveListeningAt(lan) && driveReady() && policy().Drive.active(time.Now()) {
					command(6, driveService, "restart")
				}
			}
			return
		case "clock":
			clockLoop()
			return
		case "drive":
			if serveDrive() != nil {
				os.Exit(1)
			}
			return
		}
	}
	if len(os.Args) == 2 && os.Args[1] == "watch" {
		a, err := readWatch()
		if err != nil {
			os.Exit(1)
		}
		monitor(a.plan)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "heap" {
		fmt.Print(capacity().Heap)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "boot" {
		if bootProxy() != nil {
			os.Exit(1)
		}
		return
	}
	out, e := execute(os.Stdin)
	if out == nil {
		out = node{}
	}
	if e != nil {
		out["error"] = e.Error()
	}
	json.NewEncoder(os.Stdout).Encode(out)
}
