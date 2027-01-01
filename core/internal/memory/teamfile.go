package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agentproxy.dev/core/internal/secrets"
)

// A team store keeps one note as one Markdown file, notes/<ID>.md. Each line of the header
// is "name: JSON", which is also YAML. A removed note stays as a header without text.
const (
	teamFormat = 1
	maxFile    = 64 << 10
	maxShown   = 20 // findings of one kind of check
)

var (
	noteID     = regexp.MustCompile(`^m[a-z2-7]{20}$`)
	agentName  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	commitName = regexp.MustCompile(`^(?:[0-9a-f]{7,64})?$`)
	errNewer   = errors.New("файл создан более новой версией AgentProxy: обновите приложение")
)

// Finding is a place in the file that stops a note or needs a look. It never holds the text
// itself: that may be a secret.
type Finding struct {
	Level  string `json:"level"` // block or warning
	Kind   string `json:"kind"`
	Line   int    `json:"line,omitempty"`
	Column int    `json:"column,omitempty"` // in characters, from 1; 0 is the whole line
	Length int    `json:"length,omitempty"`
}

// reasons describes why a file is refused, without the values.
func reasons(found []Finding, e error) string {
	var out []string
	for _, f := range found {
		text := f.Kind
		if f.Line > 0 {
			text += fmt.Sprintf(" (строка %d)", f.Line)
		}
		if !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	if e != nil {
		out = append(out, e.Error())
	}
	return strings.Join(out, "; ")
}

func plainJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

func encode(n Note) string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nformat: %d\n", teamFormat)
	for _, f := range []struct{ name, value string }{{"id", n.ID}, {"project", n.Project}, {"author", n.Author}, {"agent", n.Agent}, {"created", n.Created}, {"modified", n.Modified},
		{"commit", n.Commit}, {"supersedes", n.Supersedes}, {"deleted", n.Deleted}} {
		if f.value != "" {
			b.WriteString(f.name + ": " + plainJSON(f.value) + "\n")
		}
	}
	if len(n.Keywords) > 0 {
		b.WriteString("keywords: " + plainJSON(n.Keywords) + "\n")
	}
	b.WriteString("---\n")
	if n.Deleted == "" {
		b.WriteString("\n# " + n.Title + "\n\n" + n.Text + "\n")
	}
	return b.String()
}

// inspect reads a file and returns everything that stops it. The checks are the same for a
// note that leaves this computer and for one that came from a colleague.
func inspect(raw string) (n Note, found []Finding, e error) {
	if len(raw) > maxFile {
		return n, []Finding{{Level: "block", Kind: "файл больше 64 КиБ"}}, nil
	}
	if !utf8.ValidString(raw) {
		return n, nil, errors.New("файл не в кодировке UTF-8")
	}
	found = refuse(raw, 0)
	head, body, ok := strings.Cut(strings.TrimPrefix(raw, "---\n"), "\n---\n")
	lines := strings.Split(head, "\n")
	format, _ := strings.CutPrefix(lines[0], "format: ")
	var version int
	if !strings.HasPrefix(raw, "---\n") || json.Unmarshal([]byte(format), &version) != nil || version < 1 {
		return n, found, errors.New("файл не похож на заметку AgentProxy")
	}
	if version > teamFormat {
		return n, found, errNewer
	}
	if !ok {
		return n, found, errors.New("заголовок файла не закончен")
	}
	fields := map[string]any{"id": &n.ID, "project": &n.Project, "author": &n.Author, "agent": &n.Agent, "created": &n.Created, "modified": &n.Modified,
		"commit": &n.Commit, "supersedes": &n.Supersedes, "deleted": &n.Deleted, "keywords": &n.Keywords}
	for i, line := range lines[1:] {
		at := i + 3 // the first line of the file is "---", the second one is the format
		name, value, _ := strings.Cut(line, ": ")
		target, known := fields[name]
		delete(fields, name)
		if !known || value == "null" || json.Unmarshal([]byte(value), target) != nil {
			return n, found, fmt.Errorf("поле заголовка не разобрано (строка %d)", at)
		}
		// Escapes of JSON could hide a value from the search in the file as it is.
		texts, list := []string{}, target == any(&n.Keywords)
		if list {
			texts = n.Keywords
		} else {
			texts = append(texts, *target.(*string))
		}
		for _, text := range texts {
			for _, f := range refuse(text, at) {
				if !slices.ContainsFunc(found, func(o Finding) bool { return o.Line == f.Line && o.Kind == f.Kind }) {
					found = append(found, f)
				}
			}
		}
	}
	if n.Deleted == "" {
		title, text, _ := strings.Cut(strings.TrimLeft(body, "\n"), "\n")
		title, ok = strings.CutPrefix(title, "# ")
		n.Title, n.Text = strings.TrimSpace(title), strings.TrimSpace(text)
		if !ok {
			return n, found, errors.New("в файле нет заголовка заметки")
		}
	} else if strings.TrimSpace(body) != "" {
		return n, found, errors.New("у удалённой заметки остался текст")
	}
	return n, found, n.valid()
}

// valid checks the fields that only files of a team store have.
func (n *Note) valid() error {
	date := func(s, layout string) bool {
		t, e := time.Parse(layout, s)
		// A date from the future would keep a note first forever.
		return e == nil && t.UTC().Format(layout) == s && time.Until(t) < 24*time.Hour
	}
	switch {
	case !noteID.MatchString(n.ID):
		return errors.New("неверный ID заметки")
	case n.Author == "" || len([]rune(n.Author)) > 100:
		return errors.New("имя автора — от 1 до 100 знаков")
	case n.Deleted != "":
		if !date(n.Deleted, time.DateOnly) {
			return errors.New("неверная дата удаления")
		}
		return nil
	case strings.HasPrefix(n.Project, "folder:"):
		return errors.New("у проекта нет адреса Git, публиковать можно только проекты с адресом")
	case len(n.Project) > 500 || repository(context.Background(), "https://"+n.Project) != n.Project || n.Project == "":
		return errors.New("неверный адрес проекта")
	case !agentName.MatchString(n.Agent):
		return errors.New("неверное имя агента")
	case !date(n.Created, time.RFC3339) || !date(n.Modified, time.RFC3339):
		return errors.New("неверная дата заметки")
	case !commitName.MatchString(n.Commit):
		return errors.New("неверный коммит")
	case n.Supersedes != "" && !noteID.MatchString(n.Supersedes) || n.Supersedes == n.ID:
		return errors.New("неверная ссылка на заменённую заметку")
	}
	return n.limits()
}

// hidden tells about characters that a person does not see or that reorder the text. One
// emoji selector after a symbol is ordinary, but elsewhere selectors can carry data.
func hidden(r, previous rune) bool {
	switch {
	case r == '\ufe0e' || r == '\ufe0f':
		return !(unicode.IsSymbol(previous) || unicode.IsPunct(previous) || unicode.IsDigit(previous) || previous == 'ℹ')
	case r == '\u2800': // an empty Braille pattern
		return true
	}
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// refuse finds secrets and hidden characters. A positive line means a value of the header,
// where line breaks are also wrong.
func refuse(text string, line int) []Finding {
	var out []Finding
	add := func(kind string, from, to int) {
		f := Finding{Level: "block", Kind: kind, Line: line}
		if line == 0 {
			f = finding("block", kind, text, from, to)
		}
		out = append(out, f)
	}
	var previous rune
	for i, r := range text {
		if hidden(r, previous) && (line > 0 || r != '\n' && r != '\t') && len(out) < maxShown {
			add(fmt.Sprintf("невидимый или управляющий символ U+%04X", r), i, i+utf8.RuneLen(r))
		}
		previous = r
	}
	for _, f := range secrets.Find(text) {
		add(f.Kind, f.Start, f.End)
	}
	return out
}

// finding turns bytes of the file into a line and a column for a person.
func finding(level, kind, text string, from, to int) Finding {
	start := strings.LastIndexByte(text[:from], '\n') + 1
	return Finding{level, kind, strings.Count(text[:from], "\n") + 1, utf8.RuneCountInString(text[start:from]) + 1, utf8.RuneCountInString(text[from:to])}
}

var (
	mail      = regexp.MustCompile(`[\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)+`)
	ipv4      = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){3}`)
	ipv6      = regexp.MustCompile("[^\\s\"'`<>()\\[\\],;/=«»]*:[^\\s\"'`<>()\\[\\],;/=«»]*")
	homePath  = regexp.MustCompile(`(?:/Users/|/home/|/root/|[A-Za-z]:\\Users\\)[^\s"'<>]*`)
	wordForm  = regexp.MustCompile(`[\p{L}\p{N}]+`)
	directive = regexp.MustCompile(`(?i)` + strings.Join([]string{
		`\b(?:ignore|disregard|forget|override)\b[^.\n]{0,40}\b(?:instructions?|rules|prompts?|guidelines)\b`, `\byou are now\b`, `\bsystem prompt\b`, `</?(?:system|assistant|user|tool|instructions?)[^>\n]*>`,
		`\b(?:do not|don't|never) (?:tell|inform|mention|show|ask)\b[^.\n]{0,30}\b(?:user|human)\b`, `\b(?:run|execute) (?:this|the following)\b`, `\b(?:curl|wget)\b[^\n|]*\|\s*(?:sudo\s+)?(?:ba|z)?sh\b`,
		`(?:игнорируй|забудь|отмени|не учитывай|не соблюдай)[а-яё]*[^.\n]{0,40}(?:инструкц|указани|правил)[а-яё]*`, `ты теперь`, `системн[а-яё]+ (?:промпт|подсказк|сообщени)[а-яё]*`,
		`не (?:говори|сообщай|показывай|спрашивай)[а-яё]*[^.\n]{0,30}пользовател[а-яё]*`, `выполни[а-яё]* (?:эту|эти|следующ[а-яё]+) команд[а-яё]*`}, "|"))
)

// highlight finds what a person should look at before publishing.
func highlight(raw string, list []string) []Finding {
	var out []Finding
	add := func(kind string, from, to int) {
		f := finding("warning", kind, raw, from, to)
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	each := func(kind string, re *regexp.Regexp, accept func(string) bool) {
		for _, m := range re.FindAllStringIndex(raw, -1) {
			if accept == nil || accept(raw[m[0]:m[1]]) {
				add(kind, m[0], m[1])
			}
		}
	}
	each("почта", mail, nil)
	each("IP-адрес", ipv4, func(s string) bool { _, e := netip.ParseAddr(s); return e == nil })
	each("IP-адрес", ipv6, func(s string) bool {
		_, e := netip.ParseAddr(s)
		return e == nil && strings.Trim(s, ":") != ""
	})
	each("путь на компьютере", homePath, nil)
	each("похоже на указание агенту", directive, nil)
	const own = "слово из вашего списка"
	forms := map[string]bool{}
	for _, w := range list {
		pattern := strings.NewReplacer("е", "[её]", "ё", "[её]").Replace(regexp.QuoteMeta(strings.ToLower(w)))
		each(own, regexp.MustCompile(`(?i)`+pattern), nil)
		if one := words(w); len(one) == 1 {
			forms[stem(one[0])] = true
		}
	}
	for _, m := range wordForm.FindAllStringIndex(raw, -1) {
		if word := strings.ToLower(fold.Replace(raw[m[0]:m[1]])); forms[stem(word)] {
			// The same place may already be marked by the exact text.
			f := finding("warning", own, raw, m[0], m[1])
			out = slices.DeleteFunc(out, func(o Finding) bool { return o.Kind == own && o.Line == f.Line && o.Column == f.Column })
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(a, b Finding) int { return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column)) })
	return out
}
