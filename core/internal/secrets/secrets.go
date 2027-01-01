// Package secrets finds passwords, keys and private links in text. It cannot find all
// of them: a secret without a known shape or a name next to it looks like any word.
package secrets

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// Finding never holds the secret itself, so it is safe to print.
type Finding struct {
	Kind       string
	Start, End int // bytes of the text
}

// Find returns the secrets of text from left to right. Findings may overlap.
func Find(text string) []Finding {
	var out []Finding
	for _, r := range own {
		if !strings.Contains(text, r.need) {
			continue
		}
		for _, m := range r.regex.FindAllStringSubmatchIndex(text, -1) {
			group := func(i int) string {
				if 2*i >= len(m) || m[2*i] < 0 {
					return ""
				}
				return text[m[2*i]:m[2*i+1]]
			}
			if r.secret(group) {
				out = append(out, Finding{r.kind, m[0], m[1]})
			}
		}
	}
	lower := strings.ToLower(text)
	for _, r := range services() {
		if !slices.ContainsFunc(r.Keywords, func(k string) bool { return strings.Contains(lower, k) }) {
			continue
		}
		for _, m := range r.compiled().FindAllStringSubmatchIndex(text, -1) {
			if r.secret(text, m) {
				out = append(out, Finding{r.kind(), m[0], m[1]})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Finding) int { return cmp.Compare(a.Start, b.Start) })
	return out
}

// --- Our rules: links, addresses and named values, which gitleaks does not cover.

type rule struct {
	kind   string
	need   string // skip the slow expression without this text
	regex  *regexp.Regexp
	secret func(group func(int) string) bool
}

const (
	value    = `(?:"([^"\n]+)"|'([^'\n]+)'|` + "`([^`\n]+)`" + `|([^\s"'` + "`" + `]+))`
	password = `passwords?|passwd|passphrase|pwd|парол[ьяюе]`
	token    = `secret|token|(?:api|access|secret|private|preshared|auth|encryption)[_-]?key|credentials?|токен|секрет`
)

var own = []rule{
	{"закрытый ключ", "-----BEGIN", regexp.MustCompile(`-----BEGIN[ A-Z0-9_-]{0,50}PRIVATE KEY(?: BLOCK)?-----([\s\S]*?)(?:-----END[ A-Z0-9_-]{0,50}-----|\z)`), func(g func(int) string) bool { return base64Run.MatchString(g(1)) }},
	{"закрытый ключ", "Private-Lines", regexp.MustCompile(`Private-Lines: \d+\s+[A-Za-z0-9+/=\s]{16,}`), always},
	{"токен JWT", "eyJ", regexp.MustCompile(`\beyJ[\w-]{8,}(?:\.[\w-]*){2,4}`), always},
	{"токен в заголовке Authorization", "", regexp.MustCompile(`(?i)\b(?:bearer|basic)[ \t]+([\w.~+/=-]{16,})`), func(g func(int) string) bool { return digit(g(1)) }},
	{"ссылка подключения", "://", regexp.MustCompile(`(?i)\b(?:vless|vmess|trojan|ssr?|hysteria2?|hy2|tuic|snell|juicity|anytls|wireguard|naive\+(?:https|quic))://([^\s"'<>` + "`" + `]{8,})`), func(g func(int) string) bool { return strings.Contains(g(1), "@") || len(g(1)) >= 16 }},
	{"ссылка подписки", "://", regexp.MustCompile(`(?i)\b(?:clash(?:-?meta)?|mihomo|stash|surge|sing-box|v2ray(?:ng|tun)|hiddify|happ|streisand|shadowrocket|karing|nekobox|sub)://[^\s"'<>` + "`" + `]{8,}`), always},
	{"ссылка подписки", "://", regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>` + "`" + `]*/(?:subs?|subscribe|subscriptions?|getsub)/([\w=-]{8,})[^\s"'<>` + "`" + `]*`), func(g func(int) string) bool { return digit(g(1)) || strings.ToLower(g(1)) != g(1) }},
	{"ключ в адресе", "://", regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>` + "`" + `]*[?&](?:key|sig|signature|uuid|auth|pass)=([^\s&"'<>` + "`" + `]{8,})[^\s"'<>` + "`" + `]*`), func(g func(int) string) bool { return digit(g(1)) && !placeholder(g(1)) }},
	{"пароль в адресе", "://", regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/@:"'<>]*:([^\s/@"'<>]+)@`), func(g func(int) string) bool { return !placeholder(g(1)) }},
	{"токен в адресе", "://", regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://([^\s/@:"'<>]{20,})@`), func(g func(int) string) bool { return digit(g(1)) }},
	{"пароль в адресе", "@", regexp.MustCompile(`(?:^|[\s"'(=,])[\w.-]+:([^\s:/@"'<>]+)@[\w.-]+:\d{2,5}\b`), func(g func(int) string) bool { return !placeholder(g(1)) }},
	{"пароль в адресе", "", regexp.MustCompile(`\b(?:\d{1,3}(?:\.\d{1,3}){3}:\d{2,5}|[\w-]+(?:\.[\w-]+)+:\d{4,5}):[\w.@-]*[A-Za-z][\w.@-]*:([^\s:"'<>]+)`), func(g func(int) string) bool { return !placeholder(g(1)) }},
	{"пароль", "", regexp.MustCompile(`(?i)(?:` + password + `)(["'` + "`" + `]?[ \t]*(?:=>|:=|=|:)[ \t]*)` + value), func(g func(int) string) bool { return named(g, true) }},
	{"ключ или токен", "", regexp.MustCompile(`(?i)(?:` + token + `)(["'` + "`" + `]?[ \t]*(?:=>|:=|=|:)[ \t]*)` + value), func(g func(int) string) bool { return named(g, false) }},
	{"пароль", "--", regexp.MustCompile(`(?i)--[\w-]*(?:` + password + `)([ \t]+)` + value), func(g func(int) string) bool { return named(g, true) }},
	{"ключ или токен", "--", regexp.MustCompile(`(?i)--[\w-]*(?:` + token + `)([ \t]+)` + value), func(g func(int) string) bool { return named(g, false) }},
	{"пароль", "", regexp.MustCompile(`(?i)парол[ьяюе](?:[ \t]+[^\s:=—–-]+){0,3}([ \t]*(?:[:=—–]|-[ \t])[ \t]*)` + value), func(g func(int) string) bool { return named(g, true) }},
	{"ключ или токен", "", regexp.MustCompile(`(?i)(?:токен|секрет)[а-я]*(?:[ \t]+[^\s:=—–-]+){0,3}([ \t]*(?:[:=—–]|-[ \t])[ \t]*)` + value), func(g func(int) string) bool { return named(g, false) }},
}

var base64Run = regexp.MustCompile(`[A-Za-z0-9+/=]{16,}`)

func always(func(int) string) bool { return true }
func digit(s string) bool          { return strings.ContainsAny(s, "0123456789") }

// named decides whether the value after a name such as password is real. "name=value"
// is an assignment; with a space or a colon it may as well be code or a sentence.
func named(g func(int) string, password bool) bool {
	quoted := g(2) + g(3) + g(4)
	v := quoted + g(5)
	if placeholder(v) || quoted == "" && strings.Contains(v, "(") {
		return false
	}
	v = strings.TrimRight(v, ".,;:)]}")
	size := len([]rune(v))
	numeric := strings.Trim(v, "0123456789._,-") == ""
	switch {
	case size < 4 || numeric && !password:
		return false
	case g(1) == "=":
		return true
	case password:
		return digit(v) && size >= 6 || quoted != "" && !strings.Contains(v, " ") || strings.Contains(g(1), "=") && !strings.ContainsAny(v, "._")
	}
	return digit(v) && size >= 10 || quoted != "" && size >= 16 && !strings.Contains(v, " ")
}

var (
	variable = regexp.MustCompile(`^(?:\$(?:[A-Z_][A-Z0-9_]*|[a-z_]+|[{(].*)|%[A-Za-z0-9_]+%|[{\[(<].*|.*<.*|[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+|\.{0,2}/.*|~/.*|=.*|&.*|(?i:x+|\*+))$`)
	sample   = regexp.MustCompile(`(?i)^(?:your|example|placeholder|change[_-]?me|dummy|redacted|insert|enter)`)
	words    = strings.Fields("password passwd pass pwd secret token key value string str text bytes int number bool boolean true false null nil none undefined required optional empty hidden unknown await async new return func function this self args env environ keychain test demo")
)

func placeholder(v string) bool {
	v = strings.TrimRight(v, ".,;:")
	return variable.MatchString(v) || sample.MatchString(v) || slices.Contains(words, strings.ToLower(v)) ||
		// No Latin letters and digits: an ordinary Russian word or only punctuation.
		strings.IndexFunc(v, func(r rune) bool { return r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) }) < 0
}

// --- Rules of gitleaks for keys of known services, MIT License. The file is made by
// scripts/update_gitleaks_rules.py.

//go:embed gitleaks.json
var gitleaks []byte

type allowance struct {
	RegexTarget        string
	Regexes, Stopwords []string
}
type service struct {
	ID          string
	Regex       string
	Keywords    []string
	Entropy     float64
	SecretGroup int
	Allow       []allowance
	once        sync.Once
	re          *regexp.Regexp
}

var common []allowance
var services = sync.OnceValue(func() []*service {
	var file struct {
		Allow []allowance
		Rules []*service
	}
	if e := json.Unmarshal(gitleaks, &file); e != nil {
		panic(e) // the file is a part of the program and is covered by tests
	}
	common = file.Allow
	return file.Rules
})

// compiled is lazy: all the rules together take tens of milliseconds and megabytes.
func (s *service) compiled() *regexp.Regexp {
	s.once.Do(func() { s.re = regexp.MustCompile(s.Regex) })
	return s.re
}
func (s *service) kind() string {
	switch s.ID {
	case "generic-api-key":
		return "ключ или токен"
	case "private-key":
		return "закрытый ключ"
	case "jwt", "jwt-base64":
		return "токен JWT"
	}
	return "ключ сервиса (" + s.ID + ")"
}

var hash = regexp.MustCompile(`^(?:[0-9a-fA-F]{7,64}|[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}|m[a-z2-7]{20})$`)

func (s *service) secret(text string, m []int) bool {
	match := text[m[0]:m[1]]
	found := match
	if s.SecretGroup > 0 {
		found = text[m[2*s.SecretGroup]:m[2*s.SecretGroup+1]]
	} else {
		for i := 2; i < len(m); i += 2 {
			if m[i] >= 0 && m[i+1] > m[i] {
				found = text[m[i]:m[i+1]]
				break
			}
		}
	}
	// A bare hash or UUID says nothing; next to the name of a service it is a key.
	if hash.MatchString(found) && (s.ID == "generic-api-key" || strings.Trim(match, " \t\n\"'`;") == found) {
		return false
	}
	if s.Entropy > 0 && entropy(found) <= s.Entropy {
		return false
	}
	for _, a := range slices.Concat(common, s.Allow) {
		target := found
		switch a.RegexTarget {
		case "match":
			target = match
		case "line":
			target = text[strings.LastIndexByte(text[:m[0]], '\n')+1:]
			target, _, _ = strings.Cut(target, "\n")
		}
		if slices.ContainsFunc(a.Regexes, func(r string) bool { return cached(r).MatchString(target) }) {
			return false
		}
		lower := strings.ToLower(found)
		if slices.ContainsFunc(a.Stopwords, func(w string) bool { return strings.Contains(lower, w) }) {
			return false
		}
	}
	return !placeholder(found)
}

var allowed sync.Map

func cached(pattern string) *regexp.Regexp {
	if r, ok := allowed.Load(pattern); ok {
		return r.(*regexp.Regexp)
	}
	r, _ := allowed.LoadOrStore(pattern, regexp.MustCompile(pattern))
	return r.(*regexp.Regexp)
}

// entropy is Shannon's, in bits per character, as gitleaks counts it.
func entropy(s string) (sum float64) {
	counts := map[rune]float64{}
	for _, r := range s {
		counts[r]++
	}
	n := float64(len(s))
	for _, c := range counts {
		sum -= c / n * math.Log2(c/n)
	}
	return
}

// Mask replaces every secret that Find knows with its kind.
func Mask(text string) string {
	var out strings.Builder
	at := 0
	for _, f := range Find(text) {
		if f.Start >= at {
			out.WriteString(text[at:f.Start] + "[скрыто: " + f.Kind + "]")
		}
		at = max(at, f.End)
	}
	return out.String() + text[at:]
}
