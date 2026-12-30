package engine

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// Bypass applies to all profiles. Each lease keeps the policy it started with.
type Bypass struct {
	Localhost       bool     `json:"localhost"`
	PrivateNetworks bool     `json:"privateNetworks"`
	UnixSockets     bool     `json:"unixSockets"`
	Rules           []string `json:"rules"`
}

func DefaultBypass() Bypass {
	return Bypass{Localhost: true, PrivateNetworks: true, UnixSockets: runtime.GOOS == "darwin", Rules: []string{}}
}

type ipRule struct {
	start, end netip.Addr
	prefix     netip.Prefix
}

func parseRule(s string) (ipRule, string, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil || p.Addr().Is4In6() || p.Bits() == 0 {
			return ipRule{}, "", errors.New("укажите подсеть IPv4 или IPv6 с ненулевой длиной префикса")
		}
		if p != p.Masked() {
			return ipRule{}, "", fmt.Errorf("адрес сети должен быть %s", p.Masked())
		}
		return ipRule{prefix: p}, p.String(), nil
	}
	left, right, interval := strings.Cut(s, "-")
	a, err := netip.ParseAddr(strings.TrimSpace(left))
	if err != nil || a.Zone() != "" {
		return ipRule{}, "", errors.New("укажите домен, маску *.example.org, IP-адрес, подсеть или диапазон IP")
	}
	a = a.Unmap()
	if !interval {
		return ipRule{start: a, end: a}, a.String(), nil
	}
	z, err := netip.ParseAddr(strings.TrimSpace(right))
	if err != nil || z.Zone() != "" || z.Unmap().BitLen() != a.BitLen() || z.Unmap().Less(a) {
		return ipRule{}, "", errors.New("укажите границы диапазона по возрастанию в одной версии IP")
	}
	z = z.Unmap()
	if a == z {
		return ipRule{start: a, end: a}, a.String(), nil
	}
	if a.IsUnspecified() && !z.Next().IsValid() {
		return ipRule{}, "", errors.New("диапазон охватывает все адреса")
	}
	return ipRule{start: a, end: z}, a.String() + "-" + z.String(), nil
}

// Match complete DNS labels. Accept ASCII host names (including IDN in
// Punycode), never URLs, single labels or ambiguous numeric IP spellings.
func domainName(name string) (string, bool) {
	name = strings.TrimSuffix(name, ".")
	if len(name) > 253 || !strings.Contains(name, ".") {
		return "", false
	}
	var hasLetter bool
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		hasLetter = false
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
				hasLetter = true
			case c >= '0' && c <= '9', c == '-':
			default:
				return "", false
			}
		}
	}
	return strings.ToLower(name), hasLetter
}

func (p bypassPolicy) matchesDomain(host string) bool {
	if len(p.domains) == 0 {
		return false
	}
	name, ok := domainName(host)
	if !ok {
		return false
	}
	if p.domains[name] {
		return true
	}
	// A wildcard consumes at least one label. It never includes the apex.
	for i := range name {
		if name[i] == '.' && p.domains["*"+name[i:]] {
			return true
		}
	}
	return false
}

type bypassPolicy struct {
	settings Bypass
	rules    []ipRule
	domains  map[string]bool
}

func (b Bypass) compile() (bypassPolicy, error) {
	if len(b.Rules) > 256 {
		return bypassPolicy{}, errors.New("Исключения: максимум 256 строк")
	}
	p := bypassPolicy{settings: b, domains: make(map[string]bool)}
	p.settings.Rules = []string{}
	seen := make(map[string]bool)
	for i, raw := range b.Rules {
		host, wildcard := strings.CutPrefix(strings.TrimSpace(raw), "*.")
		if name, ok := domainName(host); ok {
			if wildcard {
				name = "*." + name
			}
			if !p.domains[name] {
				p.domains[name] = true
				p.settings.Rules = append(p.settings.Rules, name)
			}
			continue
		}
		rule, label, err := parseRule(raw)
		if err != nil {
			return bypassPolicy{}, fmt.Errorf("Исключения: строка %d — %w", i+1, err)
		}
		if !seen[label] {
			p.rules = append(p.rules, rule)
			p.settings.Rules = append(p.settings.Rules, label)
			seen[label] = true
		}
	}
	return p, nil
}

// Never resolve names to evaluate IP rules. Only an explicit domain match
// lets the direct dialer resolve a host. Preserve an absolute name's final dot.
func (p bypassPolicy) direct(target string) (string, bool) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "", false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return "", false
	}
	if p.settings.Localhost && strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		host = "127.0.0.1"
	}
	a, err := netip.ParseAddr(host)
	if err != nil && !strings.HasPrefix(target, "[") && p.matchesDomain(host) {
		return net.JoinHostPort(host, strconv.Itoa(int(n))), true
	}
	if err != nil || a.Zone() != "" {
		return "", false
	}
	a = a.Unmap()
	match := p.settings.Localhost && a.IsLoopback() || p.settings.PrivateNetworks && a.IsPrivate()
	for _, r := range p.rules {
		if r.prefix.Contains(a) || a.BitLen() == r.start.BitLen() && !a.Less(r.start) && !r.end.Less(a) {
			match = true
			break
		}
	}
	if !match {
		return "", false
	}
	return netip.AddrPortFrom(a, uint16(n)).String(), true
}

func (s *Store) Bypass() Bypass {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.db.Bypass
	b.Rules = slices.Clone(b.Rules)
	return b
}

func (s *Store) SetBypass(b Bypass) error { return s.saveBypass(b, false) }

// Clients without the Unix socket switch must not undo a concurrent opt-out.
func (s *Store) SetNetworkBypass(b Bypass) error { return s.saveBypass(b, true) }

func (s *Store) saveBypass(b Bypass, keepUnixSockets bool) error {
	policy, err := b.compile()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.db.Bypass
	if keepUnixSockets {
		policy.settings.UnixSockets = old.UnixSockets
	}
	s.db.Bypass = policy.settings
	if err = s.saveLocked(); err != nil {
		s.db.Bypass = old
	}
	return err
}
