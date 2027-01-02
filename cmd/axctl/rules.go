package main

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

const maxRuleBytes = 128 << 10
const maxRules = 2048

var defaults = []string{"GEOSITE,CN,DIRECT", "GEOIP,CN,DIRECT,no-resolve", "MATCH,PROXY"}
var global = []string{"MATCH,PROXY"}

// Public download hosts with verified mainland edges. These are exact DNS
// preferences, never DIRECT rules. The returned IP must still pass CN-IP.
var downloadHosts = [...]string{
	"download.microsoft.com", "dl.google.com",
	"appldnld.apple.com", "swcdn.apple.com", "swdist.apple.com", "updates.cdn-apple.com",
	"iosapps.itunes.apple.com", "osxapps.itunes.apple.com",
	"devimages-cdn.apple.com", "download.developer.apple.com", "audiocontentdownload.apple.com",
}

type routes struct {
	Mode     string
	Imported []string
	Custom   []string
	Skipped  int
	Mapped   int
}

func (r routes) mainland() bool { return r.Mode == "" || r.Mode == "cn" }

func (r routes) choices() map[string][]string {
	return map[string][]string{"cn": defaults, "global": global, "imported": r.Imported, "custom": r.Custom}
}
func (r routes) active() []string {
	if r.Mode == "" {
		return defaults
	}
	return r.choices()[r.Mode]
}

// Only translate self-contained IPv4 rules. No provider URLs, filesystem paths,
// process matchers or custom proxy groups are activated by a subscription.
func normalize(s string, targets map[string]string) (string, bool) {
	x := strings.Split(s, ",")
	if len(x) < 2 || len(x) > 4 || len(s) > 360 {
		return "", false
	}
	for i := range x {
		x[i] = strings.TrimSpace(x[i])
		if x[i] == "" || strings.IndexFunc(x[i], unicode.IsControl) >= 0 {
			return "", false
		}
	}
	x[0] = strings.ToUpper(x[0])
	i := 2
	if x[0] == "MATCH" {
		if len(x) != 2 {
			return "", false
		}
		i = 1
	} else {
		if len(x) < 3 {
			return "", false
		}
		if len(x) == 4 && !((x[0] == "IP-CIDR" || x[0] == "GEOIP") && x[3] == "no-resolve") {
			return "", false
		}
		switch x[0] {
		case "GEOSITE", "GEOIP":
			if !strings.EqualFold(x[1], "CN") {
				return "", false
			}
			x[1] = "CN"
		case "DOMAIN", "DOMAIN-SUFFIX":
			x[1] = strings.TrimSuffix(strings.ToLower(x[1]), ".")
			if !validName(x[1]) && !(x[0] == "DOMAIN-SUFFIX" && validName("example."+x[1])) {
				return "", false
			}
		case "DOMAIN-KEYWORD":
			if len(x[1]) > 100 || strings.ContainsAny(x[1], " /\\") {
				return "", false
			}
		case "IP-CIDR", "SRC-IP-CIDR":
			p, e := netip.ParsePrefix(x[1])
			if e != nil || !p.Addr().Is4() {
				return "", false
			}
			x[1] = p.Masked().String()
		case "DST-PORT", "SRC-PORT":
			port, e := strconv.Atoi(x[1])
			if e != nil || port < 1 || port > 65535 {
				return "", false
			}
			x[1] = strconv.Itoa(port)
		case "NETWORK":
			x[1] = strings.ToUpper(x[1])
			if x[1] != "TCP" && x[1] != "UDP" {
				return "", false
			}
		default:
			return "", false
		}
	}
	mapped := false
	switch strings.ToUpper(x[i]) {
	case "DIRECT", "REJECT", "PROXY":
		x[i] = strings.ToUpper(x[i])
	default:
		dest, ok := targets[x[i]]
		if !ok {
			return "", false
		}
		x[i] = dest
		mapped = true
	}
	return strings.Join(x, ","), mapped
}

func readRules(lines []string, targets map[string]string, strict bool) ([]string, int, int, error) {
	var out []string
	skipped, mapped, size := 0, 0, 0
	ended := false
	for idx, line := range lines {
		v, changed := normalize(line, targets)
		if ended || v == "" || len(out) >= maxRules-1 || size+len(v) > maxRuleBytes-32 {
			if strict {
				return nil, 0, 0, fmt.Errorf("第 %d 条规则无效，检查格式、顺序和总量", idx+1)
			}
			skipped++
			continue
		}
		if changed {
			mapped++
		}
		ended = strings.HasPrefix(v, "MATCH,")
		out = append(out, v)
		size += len(v) + 1
	}
	if len(out) > 0 && !ended {
		out = append(out, "MATCH,PROXY")
	}
	if strict && len(out) == 0 {
		return nil, 0, 0, errors.New("无有效分流规则")
	}
	return out, skipped, mapped, nil
}

func customRules(b []byte) ([]string, error) {
	var doc struct {
		Rules []string `yaml:"rules"`
	}
	if yaml.Unmarshal(b, &doc) != nil || doc.Rules == nil {
		doc.Rules = nil
		for _, line := range strings.Split(string(b), "\n") {
			line, _, _ = strings.Cut(line, "#")
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
			if line != "" {
				doc.Rules = append(doc.Rules, line)
			}
		}
	}
	entries, _, _, e := readRules(doc.Rules, nil, true)
	return entries, e
}

func provider(behavior, name string) node {
	return node{"type": "file", "format": "mrs", "behavior": behavior, "path": "./" + name}
}
func configureRules(c node, p profile) {
	r := p.Routes
	rules := []string{}
	providers := node{}
	for _, line := range r.active() {
		x := strings.Split(line, ",")
		for i := 1; i < len(x); i++ {
			if i > 1 || x[0] == "MATCH" {
				if x[i] == "PROXY" {
					x[i] = "AX-OUT"
				}
			}
		}
		switch x[0] {
		case "GEOSITE":
			x[0], x[1] = "RULE-SET", "CN-SITES"
			providers["CN-SITES"] = provider("domain", "cn-geosite.mrs")
			if x[2] == "DIRECT" {
				d := c["dns"].(node)
				direct := d["proxy-server-nameserver"]
				policy := node{"rule-set:CN-SITES": direct}
				if r.mainland() && p.DNS.DirectHTTPS {
					for _, host := range downloadHosts {
						policy[host] = direct
					}
				}
				d["nameserver-policy"] = policy
			}
		case "GEOIP":
			x[0], x[1] = "RULE-SET", "CN-IP"
			providers["CN-IP"] = provider("ipcidr", "cn-geoip.mrs")
		}
		rules = append(rules, strings.Join(x, ","))
	}
	if len(rules) == 0 {
		rules = []string{"MATCH,AX-OUT"}
	}
	if len(providers) > 0 {
		c["rule-providers"] = providers
	}
	c["rules"] = rules

	// A player may cache a CDN address past reboot or resolve it itself.
	// Recover the rule host only. Never redirect the socket, force a second
	// lookup, or change what global, imported and custom policies match.
	if r.mainland() {
		c["sniffer"] = node{
			"enable": true, "parse-pure-ip": true, "force-dns-mapping": false,
			"override-destination": false,
			"skip-dst-address":     []string{"rule-set:CN-IP"},
			"sniff": node{
				"HTTP": node{"ports": []string{"80"}},
				"TLS":  node{"ports": []string{"443"}},
				"QUIC": node{"ports": []string{"443"}},
			},
		}
	}
}

func prepare(dir, assets string, p profile) error {
	c := config(p)
	if dir == run && len(p.plan().Order) > 1 {
		id := readExitID(liveExit)
		if id == nil {
			id = readExitID(savedExit)
		}
		preferExit(c["proxy-groups"].([]node)[0]["proxies"].([]string), p, id)
	}
	if providers, ok := c["rule-providers"].(node); ok {
		for _, raw := range providers {
			name := filepath.Base(raw.(node)["path"].(string))
			b, e := os.ReadFile(filepath.Join(assets, name))
			if e != nil || len(b) == 0 || save(filepath.Join(dir, name), b) != nil {
				return errors.New("内置分流表不可用")
			}
		}
	}
	return saveJSON(dir+"/config.yaml", c)
}
