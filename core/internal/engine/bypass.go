package engine

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Bypass applies to all profiles. Each lease keeps the policy it started with.
type Bypass struct {
	Localhost       bool     `json:"localhost"`
	PrivateNetworks bool     `json:"privateNetworks"`
	Rules           []string `json:"rules"`
}

func DefaultBypass() Bypass {
	return Bypass{Localhost: true, PrivateNetworks: true, Rules: []string{}}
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
		return ipRule{}, "", errors.New("укажите IP-адрес, подсеть или диапазон IP")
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

type bypassPolicy struct {
	settings Bypass
	rules    []ipRule
}

func (b Bypass) compile() (bypassPolicy, error) {
	if len(b.Rules) > 256 {
		return bypassPolicy{}, errors.New("Исключения: максимум 256 строк")
	}
	p := bypassPolicy{settings: Bypass{Localhost: b.Localhost, PrivateNetworks: b.PrivateNetworks, Rules: []string{}}}
	seen := make(map[string]bool)
	for i, raw := range b.Rules {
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

// Match literals only. Never resolve a provider name locally to decide routing.
// Dial exactly the numeric address checked here, including for localhost.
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

func (s *Store) SetBypass(b Bypass) error {
	policy, err := b.compile()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.db.Bypass
	s.db.Bypass = policy.settings
	if err = s.saveLocked(); err != nil {
		s.db.Bypass = old
	}
	return err
}
