package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	driveMount   = "/mnt/axdata"
	drivePort    = 8443
	driveKey     = data + "/drive.key"
	driveService = "/etc/init.d/axdrive"
	reserve      = 1 << 30
)

var mmcPath = regexp.MustCompile(`^/dev/mmcblk[0-9]+p[0-9]+$`)

func dataDevice(table string) string {
	var dev string
	for line := range strings.SplitSeq(table, "\n") {
		if !strings.Contains(line, driveMount) {
			continue
		}
		before, after, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		a, b := strings.Fields(before), strings.Fields(after)
		if len(a) < 6 {
			continue
		}
		// A nested mount can silently turn an upload into a system-disk write.
		if strings.HasPrefix(a[4], driveMount+"/") {
			return ""
		}
		if a[4] != driveMount {
			continue
		}
		if dev != "" || len(b) < 2 || a[3] != "/" || b[0] != "ext4" || !mmcPath.MatchString(b[1]) {
			return ""
		}
		opts := "," + a[5] + ","
		for _, flag := range []string{"rw", "nodev", "nosuid", "noexec"} {
			if !strings.Contains(opts, ","+flag+",") {
				return ""
			}
		}
		dev = b[1]
	}
	return dev
}
func volume() (string, uint64) {
	b, _ := os.ReadFile("/proc/self/mountinfo")
	dev := dataDevice(string(b))
	if dev == "" {
		return "", 0
	}
	// Reject system partitions even if they happen to be ext4.
	allowed := false
	if exists(binding) {
		id, ok := primaryVolume()
		allowed = dev == dataBlock && ok && boundVolume(id)
	} else {
		label, _ := os.ReadFile("/sys/class/block/" + path.Base(dev) + "/uevent")
		for s := range strings.SplitSeq(strings.ToLower(string(label)), "\n") {
			switch s {
			case "partname=axdata", "partname=userdata", "partname=data", "partname=storage":
				allowed = true
			}
		}
	}
	var stat, overlay, root, block syscall.Stat_t
	var space syscall.Statfs_t
	if !allowed || syscall.Stat(dev, &block) != nil || block.Mode&syscall.S_IFMT != syscall.S_IFBLK ||
		syscall.Stat(driveMount, &stat) != nil || stat.Dev != block.Rdev ||
		syscall.Stat("/", &root) != nil || root.Dev == stat.Dev || syscall.Statfs(driveMount, &space) != nil {
		return "", 0
	}
	if syscall.Stat("/overlay", &overlay) == nil && stat.Dev == overlay.Dev {
		return "", 0
	}
	return fmt.Sprint(dev, "/", space.Fsid), space.Bavail * uint64(space.Bsize)
}
func credentialsForVolume(id string) (credentials, bool) {
	b, e := os.ReadFile(driveKey)
	var c credentials
	if e != nil || json.Unmarshal(b, &c) != nil || id == "" || c.Volume != id {
		return c, false
	}
	return c, c.valid()
}
func driveReady() bool { id, _ := volume(); _, ok := credentialsForVolume(id); return ok }
func driveStatus(lan string) node {
	id, free := volume()
	_, matched := credentialsForVolume(id)
	return node{"bound": exists(binding), "enabled": exists(driveKey), "mounted": id != "", "running": matched && exists(run+"/drive.pid") && driveListeningAt(lan), "free": free >> 20, "matched": matched}
}
func setDrive(enable bool) (string, error) {
	if !enable {
		err := removeSetting(driveKey)
		if err != nil && err != dirSyncErr {
			return "", err
		}
		// Stop serving even if the directory flush could not be confirmed.
		if command(5, driveService, "stop") != nil && driveListening() {
			return "", errors.New("文件服务停止失败")
		}
		command(6, "/etc/init.d/axclock", "restart")
		return "", err
	}
	id, free := volume()
	if id == "" || free < reserve {
		return "", errors.New("数据卷不符合挂载要求或可用空间不足 1 GiB")
	}
	if exists(driveKey) {
		return "", errors.New("凭据已存在，停用并重新启用服务可重置")
	}
	var token [24]byte
	rand.Read(token[:])
	password := base64.RawURLEncoding.EncodeToString(token[:])
	c, err := newPassword(id, password)
	if err != nil {
		return "", err
	}
	if e := saveJSON(driveKey, c); e != nil {
		return "", e
	}
	if command(6, "/etc/init.d/axclock", "restart") != nil {
		if err := removeSetting(driveKey); err != nil {
			return "", err
		}
		return "", errors.New("调度服务未启动")
	}
	if policy().Drive.active(time.Now()) {
		if command(6, driveService, "restart") != nil || !waitFor(driveListening, 5*time.Second) {
			err := removeSetting(driveKey)
			command(6, driveService, "stop")
			command(6, "/etc/init.d/axclock", "restart")
			if err != nil {
				return "", err
			}
			return "", errors.New("文件服务启动失败，检查 TLS 证书和 LAN 绑定地址")
		}
	}
	return password, nil
}

func safePath(root *os.Root, s string, create bool) bool {
	_, ok := checkedPath(root, s, create)
	return ok
}

// Listing can use the metadata that passed the path and link checks.
func checkedPath(root *os.Root, s string, create bool) (fs.FileInfo, bool) {
	if !fs.ValidPath(s) || !utf8.ValidString(s) || s == "." && create || strings.Count(s, "/") > 12 || len(s) > 1024 {
		return nil, false
	}
	if s == "." {
		return nil, true
	}
	part := ""
	for k := range strings.SplitSeq(s, "/") {
		if strings.HasPrefix(k, ".") || strings.ContainsAny(k, "\\:") || strings.IndexFunc(k, unicode.IsControl) >= 0 || len(k) > 220 {
			return nil, false
		}
		part = path.Join(part, k)
		info, e := root.Lstat(part)
		if e != nil {
			return nil, create && part == s && os.IsNotExist(e)
		}
		if !(info.Mode().IsRegular() || info.IsDir()) || info.Mode()&os.ModeSymlink != 0 {
			return nil, false
		}
		if info.Mode().IsRegular() && info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return nil, false
		}
		if part == s {
			return info, true
		}
	}
	return nil, false
}

type driveItem struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
}

type paced struct {
	io.Reader
	deadline func(time.Time) error
	end      time.Time
}

func transfer(r io.Reader, deadline func(time.Time) error) *paced {
	return &paced{Reader: r, deadline: deadline, end: time.Now().Add(45 * time.Minute)}
}

func (r *paced) Read(b []byte) (int, error) {
	start := time.Now()
	// Coalesce short TLS reads in the caller's buffer before pacing. Reset
	// the idle timeout per read, but never extend the absolute deadline.
	b = b[:min(len(b), 32768)]
	n := 0
	var e error
	for n < len(b) {
		until := time.Now().Add(45 * time.Second)
		if until.After(r.end) {
			until = r.end
		}
		if err := r.deadline(until); err != nil && !errors.Is(err, http.ErrNotSupported) {
			e = err
			break
		}
		var k int
		k, e = r.Reader.Read(b[n:])
		n += k
		if e != nil || k == 0 {
			break
		}
	}
	// Charge each chunk separately. A slow peer or eMMC stall must not
	// accumulate transfer credit and produce a catch-up burst.
	const rate = 4 << 20
	delay := time.Duration(n)*time.Second/rate - time.Since(start)
	if delay > 0 {
		time.Sleep(delay)
	}
	return n, e
}

type cloud struct {
	addr     string
	root     *os.Root
	auth     driveAuth
	sessions driveSessions
	busy     chan bool
	page     []byte
	space    func() (uint64, bool)
}

// A file sync alone does not commit links, unlinks or directory entries.
// Keep the transfer slot until the namespace change has also reached disk.
func syncDirectory(root *os.Root, dir string) error {
	f, err := root.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (d *cloud) acknowledge(w http.ResponseWriter, name string, status int, staged bool) {
	parent := path.Dir(name)
	// Staging is always in the drive root, including for nested uploads.
	if syncDirectory(d.root, parent) != nil || staged && parent != "." && syncDirectory(d.root, ".") != nil {
		driveError(w, "目录已变更，但无法确认写入存储。请刷新核对并检查数据盘。", "Directory changed, but the write could not be confirmed. Refresh and check the drive.", 500)
		return
	}
	w.WriteHeader(status)
}

func driveError(w http.ResponseWriter, zh, en string, status int) {
	if w.Header().Get("Content-Language") == "en" {
		http.Error(w, en, status)
		return
	}
	http.Error(w, zh, status)
}

func (d *cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	language := "zh-CN"
	if query.Get("lang") == "en" {
		language = "en"
	}
	w.Header().Set("Content-Language", language)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !driveHost(r.Host, d.addr, savedName(accessFile)) {
		driveError(w, "仅允许 LAN 访问", "LAN access only", 403)
		return
	}
	if r.Method != "GET" && (r.Header.Get("Origin") != "https://"+r.Host || r.Header.Get("X-AX-Drive") != "1") {
		driveError(w, "请求来源无效", "Invalid request origin", 403)
		return
	}
	if r.Method == "POST" && r.URL.Path == "/logout" {
		d.sessions.logout(w, r)
		return
	}
	c, code := d.authenticate(w, r)
	if code == 429 {
		w.Header().Set("Retry-After", "1")
		driveError(w, "请稍后再试", "Try again later", 429)
		return
	}
	if code == 503 {
		driveError(w, "凭据不可用", "Credentials unavailable", 503)
		return
	}
	if code != 0 {
		driveDenied(w, r)
		return
	}
	free, valid := d.space()
	active, matched := d.auth.load()
	if matched && active != c {
		driveDenied(w, r)
		return
	}
	if !valid || !matched {
		driveError(w, "挂载、凭据或调度状态已变更，访问暂停", "Access paused because the drive, credentials or schedule changed", 503)
		return
	}
	if r.Method == "POST" && r.URL.Path == "/login" {
		d.sessions.issue(w, r, c, r.Header.Get("X-AX-Remember") == "1")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(d.page)
		return
	}
	select {
	case d.busy <- true:
		defer func() { <-d.busy }()
	default:
		driveError(w, "传输通道占用中", "A transfer is already in progress", 429)
		return
	}
	if available() < 80 {
		driveError(w, "可用内存不足，文件操作暂停", "Low memory. File operations paused.", 503)
		return
	}
	if r.Method == "POST" && r.URL.Path == "/password" {
		http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
		d.auth.change(w, r, c)
		return
	}
	name := query.Get("path")
	if !safePath(d.root, name, r.Method != "GET") {
		driveError(w, "路径不可用", "Path unavailable", 400)
		return
	}
	if r.Method == "POST" && (r.URL.Path == "/file" || r.URL.Path == "/folder") {
		if !roomForEntry(d.root, path.Dir(name)) {
			driveError(w, "目录容量上限为 1,000 项", "A folder can contain up to 1,000 items", 409)
			return
		}
	}
	switch r.Method + " " + r.URL.Path {
	case "POST /move":
		d.move(w, name, r.URL.Query().Get("to"))
	case "GET /list":
		dir, e := d.root.Open(name)
		if e != nil {
			driveError(w, "目录不可用", "Folder unavailable", 404)
			return
		}
		defer dir.Close()
		list := []driveItem{}
		for {
			if r.Context().Err() != nil {
				return
			}
			entries, e := dir.ReadDir(128)
			if e == io.EOF {
				break
			}
			if e != nil {
				driveError(w, "读取目录失败", "Could not read this folder", 500)
				return
			}
			for _, entry := range entries {
				p := path.Join(name, entry.Name())
				f, ok := checkedPath(d.root, p, false)
				if !ok || f == nil {
					continue
				}
				if len(list) >= 1000 {
					driveError(w, "目录超出 1,000 项显示上限", "This folder exceeds the 1,000-item display limit", 409)
					return
				}
				list = append(list, driveItem{entry.Name(), f.IsDir(), f.Size(), f.ModTime().Unix()})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(node{"items": list, "free": free >> 20})
	case "GET /file":
		f, e := d.root.Open(name)
		if e != nil {
			driveError(w, "文件或页面不存在", "File or page not found", 404)
			return
		}
		defer f.Close()
		stat, e := f.Stat()
		if e != nil || !stat.Mode().IsRegular() {
			driveError(w, "文件或页面不存在", "File or page not found", 404)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
		w.Header().Set("Content-Length", fmt.Sprint(stat.Size()))
		io.Copy(w, transfer(f, http.NewResponseController(w).SetWriteDeadline))
	case "POST /folder":
		if free <= reserve || d.root.Mkdir(name, 0700) != nil {
			driveError(w, "目录已存在或空间不足", "Folder already exists or space is low", 409)
			return
		}
		d.acknowledge(w, name, http.StatusCreated, false)
	case "POST /file":
		if r.ContentLength < 0 || r.ContentLength > 4<<30 || uint64(r.ContentLength)+reserve > free {
			driveError(w, "单文件上限 4 GiB，需保留 1 GiB 空间", "Maximum 4 GiB per file. Keep 1 GiB free.", 413)
			return
		}
		if _, e := d.root.Lstat(name); !os.IsNotExist(e) {
			driveError(w, "同名文件已存在", "A file with this name already exists", 409)
			return
		}
		// Only one transfer; a process crash can leave at most one partial upload.
		tmp := ".ax-upload"
		f, e := d.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			driveError(w, "无法创建临时文件", "Could not create a temporary file", 500)
			return
		}
		defer func() {
			if f != nil {
				f.Close()
			}
			if tmp != "" {
				d.root.Remove(tmp)
			}
		}()
		src := io.LimitReader(r.Body, r.ContentLength)
		n, e := io.Copy(f, transfer(src, http.NewResponseController(w).SetReadDeadline))
		valid := e == nil && n == r.ContentLength && f.Sync() == nil
		closeErr := f.Close()
		f = nil
		// Link only if the final path still does not exist, then unlink the staging name.
		remaining, stillValid := d.space()
		if closeErr != nil || !valid || !stillValid || remaining < reserve || d.root.Link(tmp, name) != nil {
			driveError(w, "上传未完成，文件未提交", "Upload interrupted. The file was not saved.", 500)
			return
		}
		if d.root.Remove(tmp) != nil {
			driveError(w, "文件已写入，临时文件清理失败，请检查数据盘", "File saved, but cleanup failed. Check the drive.", 500)
			return
		}
		tmp = ""
		d.acknowledge(w, name, http.StatusCreated, true)
	case "POST /remove":
		if d.root.Remove(name) != nil {
			driveError(w, "删除失败，仅支持文件或空目录", "Could not delete. Only files and empty folders can be deleted.", 409)
			return
		}
		d.acknowledge(w, name, http.StatusNoContent, false)
	default:
		driveError(w, "文件或页面不存在", "File or page not found", 404)
	}
}

func certBytes(path, kind string) []byte {
	b, _ := os.ReadFile(path)
	if bytes.HasPrefix(b, []byte("-----")) {
		return b
	}
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b})
}
func serveDrive() error {
	id, _ := volume()
	c, ok := credentialsForVolume(id)
	if !ok || !policy().Drive.active(time.Now()) {
		return errors.New("volume unavailable")
	}
	os.WriteFile("/proc/self/oom_score_adj", []byte("750"), 0600)
	page, e := os.ReadFile("/usr/share/axgate/drive.html")
	if e != nil {
		return e
	}
	pair, e := tls.X509KeyPair(certBytes("/etc/uhttpd.crt", "CERTIFICATE"), certBytes("/etc/uhttpd.key", "EC PRIVATE KEY"))
	if e != nil {
		return e
	}
	// Bind only to br-lan. Never fall back to all addresses if LAN is down.
	lc := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var result error
		if e := raw.Control(func(fd uintptr) { result = syscall.BindToDevice(int(fd), "br-lan") }); e != nil {
			return e
		}
		return result
	}}
	ip := lanAddress()
	if ip == "" {
		return errors.New("LAN address unavailable")
	}
	l, e := lc.Listen(context.Background(), "tcp4", ip+":8443")
	if e != nil {
		return e
	}
	defer l.Close()
	mount, e := os.OpenRoot(driveMount)
	if e != nil {
		return e
	}
	defer mount.Close()
	if vol, _ := volume(); vol != c.Volume {
		return errors.New("volume changed")
	}
	if e = mount.Mkdir("AX-Cloud", 0700); e != nil && !os.IsExist(e) {
		return e
	}
	if e = syncDirectory(mount, "."); e != nil {
		return e
	}
	if !safePath(mount, "AX-Cloud", false) {
		return errors.New("unsafe data root")
	}
	root, e := mount.OpenRoot("AX-Cloud")
	if e != nil {
		return e
	}
	defer root.Close()
	if err := root.Remove(".ax-upload"); err == nil {
		if err := syncDirectory(root, "."); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	d := &cloud{addr: l.Addr().String(), root: root, auth: driveAuth{load: func() (credentials, bool) { return credentialsForVolume(c.Volume) }, replace: replacePassword}, busy: make(chan bool, 1), page: page, space: func() (uint64, bool) {
		id, n := volume()
		_, ok := credentialsForVolume(id)
		return n, ok && id == c.Volume && policy().Drive.active(time.Now())
	}}
	srv := &http.Server{Handler: d, TLSConfig: &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}, ReadHeaderTimeout: 6 * time.Second, IdleTimeout: 15 * time.Second, ReadTimeout: 45 * time.Minute, WriteTimeout: 45 * time.Minute, MaxHeaderBytes: 16384}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	go func() { <-ctx.Done(); srv.Close() }()
	if e := srv.ServeTLS(l, "", ""); !errors.Is(e, http.ErrServerClosed) {
		return e
	}
	return nil
}
