package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"
)

const (
	maxYAML  = 1 << 20
	maxHosts = 32 << 20

	maxNodes   = 512
	hostsAgent = "ax1800Pro/1.0"
)

type node = map[string]any
type profile struct {
	Plan     plan
	DNS      dnsPlan `json:",omitzero"`
	Routes   routes
	Nodes    []node
	Selected int
	Enabled  bool
}
type request struct {
	Peer     string
	Revision string
	Plan     string
	Op       string
	Index    *int
	URL      string
}

type importData struct {
	yaml  []byte
	rules []string
	names []string
	stats stats
}

func (r request) readImport(src io.Reader) (importData, error) {
	var d importData
	if r.URL != "" {
		agent := clashAgent
		if r.Op == "merge" || r.Op == "replace" || r.Op == "hosts-check" {
			agent = hostsAgent
		}
		body, err := fetch(r.URL, agent)
		if err != nil {
			return d, err
		}
		defer body.Close()
		src = body
	}
	var err error
	switch r.Op {
	case "merge", "replace", "hosts-check":
		buf := bufio.NewReader(src)
		sample, _ := buf.Peek(2048)
		if dnsConfig(sample) {
			return d, errors.New("这是 DNS 上游配置，不能用作 Hosts 屏蔽表")
		}
		if r.Op == "hosts-check" {
			// No file is being published. Counting needs the index but no sort.
			set := newDomains(capacity().Hosts)
			err = set.readImport(buf)
			d.stats = set.stats
		} else {
			d.names, d.stats, err = readHosts(hostsDir, r.Op == "merge", buf)
		}
	case "import":
		d.yaml, err = bounded(src, maxYAML)
	case "route-custom":
		b, e := io.ReadAll(io.LimitReader(src, maxRuleBytes+1))
		switch {
		case e != nil || len(b) == 0:
			err = errors.New("代理分流规则为空或读取失败")
		case dnsConfig(b):
			err = errors.New("这是 DNS 上游配置，不能用于代理分流。请导入 Clash rules 或逐行填写分流规则")
		case len(b) > maxRuleBytes:
			err = errors.New("代理分流规则超过 128 KiB，原策略未变")
		default:
			d.rules, err = customRules(bytes.TrimPrefix(b, []byte("\ufeff")))
		}
	}
	return d, err
}

func publicIP(a netip.Addr) bool {
	a = a.Unmap()
	return a.Is4() && a.IsGlobalUnicast() && !a.IsPrivate() &&
		!netip.MustParsePrefix("100.64.0.0/10").Contains(a) &&
		!netip.MustParsePrefix("198.18.0.0/15").Contains(a) && a.As4()[0] != 0 && a.As4()[0] < 224
}

func validSource(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(raw) > 4096 || strings.ContainsAny(raw, " #\\\t\n\r") {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return err != nil || publicIP(ip)
}

// Recheck each redirect and connect to the checked numeric address. TLS still verifies the hostname.
func fetch(raw string, agent string) (io.ReadCloser, error) {
	invalid := errors.New("仅接受公网 HTTPS URL，禁止内嵌账号和密码")
	check := func(u *url.URL) bool { return u != nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil }
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || !check(u) || len(raw) > 4096 {
		return nil, invalid
	}
	tr := &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32768,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, e := net.SplitHostPort(address)
			if e != nil {
				return nil, invalid
			}
			ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
			if e != nil {
				return nil, e
			}
			var last error
			blocked := false
			for _, ip := range ips {
				if !publicIP(ip) {
					blocked = blocked || ip.IsUnspecified() || ip.IsLoopback()
					continue
				}
				c, e := (&net.Dialer{Timeout: 4 * time.Second}).DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), port))
				if e == nil {
					return c, nil
				}
				last = e
			}
			if last != nil {
				return nil, last
			}
			if blocked {
				return nil, errBlockedDNS
			}
			return nil, invalid
		}}
	timeout := 18 * time.Second
	if agent == hostsAgent {
		// Large Hosts tables can take longer over a travel link. Bound
		// negotiation separately from the streamed and size-limited body.
		tr.TLSHandshakeTimeout = 8 * time.Second
		tr.ResponseHeaderTimeout = 15 * time.Second
		timeout = 90 * time.Second
	}
	client := &http.Client{Timeout: timeout, Transport: tr, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		// A subscription URL can carry a token in its query or path.
		r.Header.Del("Referer")
		if len(via) > 3 || !check(r.URL) {
			return invalid
		}
		return nil
	}}
	req, e := http.NewRequest("GET", u.String(), nil)
	if e != nil {
		return nil, invalid
	}
	return download(req, agent, client.Do)
}

type downloadProblem struct{ message string }

func (e *downloadProblem) Error() string { return e.message }

var subscriptionTimeout = &downloadProblem{"订阅服务超时（HTTP 504）。若需网页激活，请激活后再刷新。"}
var errBlockedDNS = &downloadProblem{"订阅域名解析为屏蔽或回环地址，请检查 Hosts 过滤和上游 DNS。"}

func classifyDownload(err error) error {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var netErr net.Error
	switch {
	case errors.Is(err, errBlockedDNS):
		return errBlockedDNS
	case errors.As(err, &dnsErr):
		return &downloadProblem{"订阅域名解析失败，请检查 DNS 和上联网络。"}
	case errors.As(err, &certErr):
		return &downloadProblem{"订阅服务器证书校验失败，请核对路由器时间和订阅域名。"}
	case errors.As(err, &netErr) && netErr.Timeout():
		return &downloadProblem{"连接订阅服务器超时，请稍后重试。"}
	}
	return &downloadProblem{"无法连接订阅服务器，请检查上联和 HTTPS 地址。"}
}

// Prefer the compatible client identifier. On a gateway timeout only,
// try the native core identifier once with the same transport policy.
func download(req *http.Request, agent string, do func(*http.Request) (*http.Response, error)) (io.ReadCloser, error) {
	req.Header.Set("User-Agent", agent)
	res, e := do(req)
	if e == nil && res.StatusCode == http.StatusGatewayTimeout && agent == clashAgent {
		res.Body.Close()
		retry := req.Clone(req.Context())
		retry.Header.Set("User-Agent", coreAgent)
		res, e = do(retry)
	}
	if e != nil {
		return nil, classifyDownload(e)
	}
	if res.StatusCode != 200 {
		defer res.Body.Close()
		if agent == clashAgent {
			msg := "订阅服务返回 HTTP " + strconv.Itoa(res.StatusCode)
			switch res.StatusCode {
			case 504:
				return nil, subscriptionTimeout
			case 401, 403:
				msg += "，请核对订阅权限或网页激活状态。"
			case 404:
				// Some providers use 404 for an expired activation window.
				// Never display or store the response, which may contain a token.
				body, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
				if bytes.Contains(body, []byte("激活")) && (bytes.Contains(body, []byte("过期")) || bytes.Contains(body, []byte("未激活"))) {
					return nil, &downloadProblem{"订阅未激活或激活已过期（HTTP 404）。请在服务商用户中心激活订阅，随后立即刷新。"}
				}
				fallthrough
			case 410:
				msg += "，请检查订阅地址是否已失效。"
			case 429:
				msg += "，请求过于频繁，请稍后重试。"
			}
			return nil, &downloadProblem{msg}
		}
		return nil, &downloadProblem{"下载失败，HTTP " + strconv.Itoa(res.StatusCode)}
	}
	if agent == hostsAgent && res.ContentLength > maxHosts {
		res.Body.Close()
		return nil, &downloadProblem{"超过 32 MiB，已取消下载"}
	}
	return res.Body, nil
}

func dnsConfig(b []byte) bool {
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		line = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("\ufeff")))
		if len(line) == 0 || line[0] == '#' || line[0] == '!' {
			continue
		}
		for _, p := range []string{"[/", "tcp://", "udp://", "https://", "tls://", "quic://", "h3://", "server=/"} {
			if bytes.HasPrefix(line, []byte(p)) {
				return true
			}
		}
		return false
	}
	return false
}

func bounded(r io.Reader, limit int) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if e != nil || len(b) == 0 || len(b) > limit {
		return nil, errors.New("输入为空、读取失败或超出大小限制")
	}
	return bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), nil
}

var allowed = map[string]bool{}

func init() {
	for _, k := range strings.Fields(`name type server port username password uuid alterId cipher udp tls sni servername network flow encryption ws-opts grpc-opts h2-opts http-opts reality-opts xhttp-opts client-fingerprint fingerprint alpn packet-encoding packet-addr xudp udp-over-tcp udp-over-tcp-version tfo obfs obfs-password up down ports hop-interval congestion-controller udp-relay-mode reduce-rtt heartbeat-interval auth-str auth protocol fast-open plugin plugin-opts smux skip-cert-verify disable-sni`) {
		allowed[k] = true
	}
}
func simple(v any, depth int) bool {
	if depth > 6 {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			switch strings.ToLower(k) {
			case "private-key", "certificate", "ca", "ca-cert", "client-cert", "client-key", "dialer-proxy", "interface-name", "routing-mark", "command", "exec", "file", "path-file":
				return false
			}
			if !simple(val, depth+1) {
				return false
			}
		}
	case []any:
		for _, val := range x {
			if !simple(val, depth+1) {
				return false
			}
		}
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0)
	case int, uint64, int64, bool, nil:
	case string:
		return len(x) < 8192 && !strings.ContainsAny(x, "\x00\r\n")
	default:
		return false
	}
	return true
}

func sanitize(n node) (node, bool) {
	name, _ := n["name"].(string)
	typ, _ := n["type"].(string)
	host, _ := n["server"].(string)
	if strings.TrimSpace(name) == "" || len(name) > 256 || strings.IndexFunc(name, unicode.IsControl) >= 0 || host == "" || len(host) > 255 || strings.ContainsAny(host, "/ \t@\\\n\r") {
		return nil, false
	}
	switch typ {
	case "ss", "trojan", "vmess", "vless", "hysteria2", "tuic", "anytls", "http", "socks5":
	default:
		return nil, false
	}
	var port int
	switch v := n["port"].(type) {
	case int:
		port = v
	case string:
		port, _ = strconv.Atoi(v)
	case float64: // JSON numbers from the saved profile
		if v == math.Trunc(v) && v >= 1 && v <= 65535 {
			port = int(v)
		}
	}
	if port < 1 || port > 65535 {
		return nil, false
	}
	if plugin, ok := n["plugin"]; ok && plugin != "obfs" && plugin != "v2ray-plugin" && plugin != "" {
		return nil, false
	}
	cleaned := node{}
	for k, v := range n {
		if allowed[k] {
			cleaned[k] = v
		}
	}
	cleaned["port"] = port
	if !simple(cleaned, 0) {
		return nil, false
	}
	return cleaned, true
}

func parseProfile(b []byte) (profile, int, error) {
	var doc struct {
		Rules  []string `yaml:"rules"`
		Groups []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
		Proxies []node `yaml:"proxies"`
	}
	var p profile
	if len(b) > maxYAML || yaml.Unmarshal(b, &doc) != nil || len(doc.Proxies) == 0 {
		return p, 0, errors.New("缺少 Clash YAML proxies 列表，不支持仅含 providers 的配置或 Base64 节点串")
	}
	if len(doc.Proxies) > maxNodes {
		return p, 0, errors.New("节点数量超过 512")
	}
	seen := map[string]bool{}
	for _, n := range doc.Proxies {
		m, ok := sanitize(n)
		if !ok {
			continue
		}
		name := m["name"].(string)
		if seen[name] {
			continue
		}
		seen[name] = true
		p.Nodes = append(p.Nodes, m)
	}
	if len(p.Nodes) == 0 {
		return p, 0, errors.New("无有效节点，检查协议、名称和端口")
	}
	targets := map[string]string{}
	for name := range seen {
		targets[name] = "PROXY"
	}
	for _, g := range doc.Groups {
		dest := "PROXY"
		if len(g.Proxies) == 1 && (g.Proxies[0] == "DIRECT" || g.Proxies[0] == "REJECT") {
			dest = g.Proxies[0]
		}
		targets[g.Name] = dest
	}
	p.Routes.Mode = "cn"
	p.Routes.Imported, p.Routes.Skipped, p.Routes.Mapped, _ = readRules(doc.Rules, targets, false)
	return p, len(doc.Proxies) - len(p.Nodes), nil
}

func importProfile(old profile, b []byte) (profile, int, error) {
	next, skipped, e := parseProfile(b)
	if e != nil {
		return profile{}, 0, e
	}
	next.Enabled = old.Enabled
	next.DNS = old.DNS
	next.Routes.Custom = old.Routes.Custom
	if old.Routes.Mode != "" {
		next.Routes.Mode = old.Routes.Mode
	}
	if next.Routes.Mode == "imported" && (len(next.Routes.Imported) == 0 || next.Routes.Skipped > 0 || next.Routes.Mapped > 0) {
		return profile{}, 0, errors.New("新订阅规则无法完整映射，切换为内置策略后再导入")
	}
	if e = remap(old, &next); e != nil {
		return profile{}, 0, e
	}
	return next, skipped, nil
}

// The subscription cannot overwrite listeners, routing, logging or control interfaces.
func config(p profile) node {
	direct, proxy := p.DNS.resolvers()
	c := node{
		"mode": "rule", "log-level": "warning", "ipv6": false, "allow-lan": true, "bind-address": "*",
		"tproxy-port": 7895, "find-process-mode": "off", "udp-timeout": 90,
		// Mihomo's cache is under /tmp. A procd respawn can reuse the
		// working selection without writing node choices to flash.
		"profile": node{"store-selected": len(p.plan().Order) > 1, "store-fake-ip": false},
		"dns": node{
			"enable": true, "listen": "127.0.0.1:1053", "ipv6": false, "enhanced-mode": "redir-host",
			"default-nameserver":      direct,
			"proxy-server-nameserver": direct,
			"nameserver":              proxy,
		},
	}
	setNodes(c, p)
	configureRules(c, p)
	return c
}
