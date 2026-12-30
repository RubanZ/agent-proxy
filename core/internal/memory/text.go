package memory

import (
	"slices"
	"strings"
	"unicode"

	"github.com/kljensen/snowball/english"
	"github.com/kljensen/snowball/russian"
)

// Text pasted on a Mac may hold й and ё as two characters; ё is optional in Russian.
var fold = strings.NewReplacer("и\u0306", "й", "И\u0306", "Й", "е\u0308", "е", "Е\u0308", "Е", "ё", "е", "Ё", "Е")

// words returns lower-case word forms. A camelCase name also gives its parts.
func words(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(fold.Replace(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		out = append(out, strings.ToLower(w))
		runes, from := []rune(w), 0
		for i := 1; i <= len(runes); i++ {
			if i == len(runes) && from > 0 || i < len(runes) && unicode.IsLower(runes[i-1]) && unicode.IsUpper(runes[i]) {
				out = append(out, strings.ToLower(string(runes[from:i])))
				from = i
			}
		}
	}
	return out
}

// stem reduces a word form: FTS5 itself does not know Russian endings.
func stem(w string) string {
	if len(w) > 128 {
		return w // not a word: a hash or encoded data
	}
	if strings.IndexFunc(w, func(r rune) bool { return r > unicode.MaxASCII }) < 0 {
		return english.Stem(w, true)
	}
	if strings.IndexFunc(w, func(r rune) bool { return !unicode.Is(unicode.Cyrillic, r) }) >= 0 {
		return w
	}
	s := []rune(russian.Stem(w, true))
	// A vowel appears only in some forms: ошибка — ошибок, настройка — настроек.
	if n := len(s); n > 4 && s[n-1] == 'к' && (s[n-2] == 'о' || s[n-2] == 'е') {
		if s[n-2] == 'е' && strings.ContainsRune("аеиоуыэюя", s[n-3]) {
			return string(s[:n-2]) + "йк"
		}
		return string(s[:n-2]) + "к"
	}
	return string(s)
}
func stems(s string) string {
	list := words(s)
	for i, w := range list {
		list[i] = stem(w)
	}
	return strings.Join(list, " ")
}

func set(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// Words that say nothing about the subject.
var stop = set(`а без более бы был была были было быть в вам вас весь во вот все всего всех вы где да для до его ее если есть еще же за и из или им их к как какой какая какие когда кто ли мне мы на над надо нам нас не него нет ни но ну о об он она они оно от очень по под после потом почему при про раз с сейчас со так такой там тебе тем то тоже только тут ты у уже хочу чем что чтобы эта эти это этот этого я пожалуйста привет спасибо нужно можно
a an and are as at be but by can could do does for from had has have hello hi how i if in into is it its me my no not of on or our please should so thanks that the their then there these this to us was we what when where which who why will with would you your`)

// Verbs and nouns of almost any request to a coding agent: no reason for a hint.
var generic = map[string]bool{}

func init() {
	for _, w := range words(`добавь добавить сделай сделать исправь исправить почини починить проверь проверить посмотри посмотреть покажи напиши написать измени изменить удали удалить обнови обновить запусти запустить создай создать объясни найди найти работает работа код файл файлы тест тесты проект проблема задача функция новый новая старый продолжай давай
add fix make update change check look show write create delete remove run explain find work code file test project issue problem task function new old continue use need want get set let`) {
		generic[stem(w)] = true
	}
}

type term struct {
	form, stem string
	count      int // notes with this stem
}

// query keeps the first distinct meaningful words of a request.
func query(text string, hint bool) []term {
	var out, weak []term
	for _, w := range words(text) {
		t := term{form: w, stem: stem(w)}
		if t.stem == "" || slices.ContainsFunc(out, func(o term) bool { return o.stem == t.stem }) {
			continue
		}
		if stop[w] || hint && generic[t.stem] {
			weak = append(weak, t)
			continue
		}
		if out = append(out, t); len(out) == maxTerms {
			break
		}
	}
	if len(out) == 0 && !hint {
		return weak[:min(len(weak), maxTerms)]
	}
	return out
}

// visible removes characters that hide or reorder text for the person reading it.
func visible(s string, lines bool) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && lines, r == '\t' && lines:
			return r
		case r == '\n', r == '\t', r == '\r', r == '\u2028', r == '\u2029':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s))
}
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
