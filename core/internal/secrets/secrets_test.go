package secrets

import (
	"strings"
	"testing"
)

// Every secret here is invented. The pieces are joined at run time, so that secret
// scanners of code hosts do not take this file for a leak.
func j(parts ...string) string { return strings.Join(parts, "") }

const (
	random = "k3Vq9ZtB7xLm2RwYc8NfHd5PsJ4gTa6UeQ1o"
	hex32  = "9f3ac17be0524d68b1c7e2f09a4d5b83"
	uuid   = "3f2b8c1e-7a4d-4e19-9c55-0d1e6b7a8f42"
	commit = "1527c00eece9c2f06bac4032811f35c6eeac6b63"
)

var body64 = j("MIIEpAIBAAKCAQEA", random, random, "\n", random, random, "\n")

func TestFindsSecrets(t *testing.T) {
	for name, c := range map[string]struct{ text, value string }{
		"закрытый ключ":          {j("ключ:\n-----BEGIN RSA PRIV", "ATE KEY-----\n", body64, "-----END RSA PRIV", "ATE KEY-----"), body64},
		"ключ OpenSSH без конца": {j("-----BEGIN OPENSSH PRIV", "ATE KEY-----\n", body64), body64},
		"ключ в одной строке":    {j(`"-----BEGIN PRIV`, `ATE KEY-----\n`, random, random, `\n-----END PRIV`, `ATE KEY-----\n"`), random},
		"ключ PuTTY":             {j("Private-", "Lines: 2\n", body64), body64},
		"GitHub":                 {j("токен gh", "p_", random), random},
		"GitHub fine-grained":    {j("github", "_pat_", random, random, random[:10]), random},
		"GitLab":                 {j("gl", "pat-", random[:20]), random[:20]},
		"Anthropic":              {j("sk-", "ant-api03-", random, random, random[:21], "AA"), random},
		"OpenAI":                 {j("sk-", "proj-", random, random[:22], "T3Blbk", "FJ", random, random[:22]), random},
		"AWS":                    {j("AK", "IA", "Q3EGTR7XKLMZ2WVB"), "Q3EGTR7XKLMZ2WVB"},
		"Google":                 {j("AI", "za", random[:35]), random[:35]},
		"Slack":                  {j("xo", "xb-", "3141592653589-", "2718281828459-", random[:24]), random[:24]},
		"Stripe":                 {j("sk_", "live_", random[:24]), random[:24]},
		"Telegram":               {j("telegram bot: 5820", "174936:AA", random[:33]), random[:33]},
		"npm":                    {j("np", "m_", strings.ToLower(random)), strings.ToLower(random)},
		"JWT":                    {j("ey", "JhbGciOiJIUzI1NiJ9.ey", "JzdWIiOiIxMjM0NTY3ODkwIn0.", random), random},
		"Bearer":                 {j("curl -H 'Authorization: Bear", "er ", random, "'"), random},
		"Basic":                  {j("Authorization: Bas", "ic dXNlcjpxd2VydHkxMjM0"), "dXNlcjpxd2VydHkxMjM0"},
		"база данных":            {"postgres://app:Tr0ub4dor@db.example.org:5432/app", "Tr0ub4dor"},
		"прокси":                 {"socks5://ivan:qwerty@10.0.0.5:1080", "qwerty"},
		"прокси без схемы":       {"работает через ivan:qwerty@proxy.example.org:3128", "qwerty"},
		"прокси через двоеточия": {"10.0.0.5:8080:ivan:qwerty", "qwerty"},
		"токен вместо логина":    {"https://" + strings.ToLower(random) + "@git.example.org/a.git", strings.ToLower(random)},
		"password=":              {"DB_PASSWORD=hunter", "hunter"},
		"пароль со знаками":      {"password=a;b,c&d", "a;b,c&d"},
		"password в JSON":        {`{"password": "correcthorse"}`, "correcthorse"},
		"password в YAML":        {"password: Tr0ub4dor", "Tr0ub4dor"},
		"password в параметре":   {"mysql --password hunter2", "hunter2"},
		"пароль по-русски":       {"Пароль от стенда: Tr0ub4dor", "Tr0ub4dor"},
		"пароль через тире":      {"пароль — Tr0ub4dor", "Tr0ub4dor"},
		"token=":                 {"API_TOKEN=" + hex32, hex32},
		"хеш как ключ":           {"api_key=" + commit, commit},
		"секрет UUID":            {"client_secret: " + uuid, uuid},
		"apiKey в коде":          {`const apiKey = "` + random[:16] + `"`, random[:16]},
		"WireGuard":              {"PrivateKey = " + random + "abcdefg=", random},
		"vless":                  {j("vle", "ss://", uuid, "@host.example.org:443?security=reality#x"), uuid},
		"vmess":                  {j("vme", "ss://", "eyJhZGQiOiJob3N0LmV4YW1wbGUub3JnIn0="), "eyJhZGQiOiJob3N0LmV4YW1wbGUub3JnIn0="},
		"trojan":                 {j("tro", "jan://", "qwerty@host.example.org:443"), "qwerty"},
		"ss":                     {j("s", "s://", "YWVzLTI1Ni1nY206cXdlcnR5@host.example.org:8388"), "YWVzLTI1Ni1nY206cXdlcnR5"},
		"hysteria2":              {j("hyster", "ia2://", "qwerty@host.example.org:443"), "qwerty"},
		"hy2":                    {j("hy", "2://", "qwerty@host.example.org:443"), "qwerty"},
		"tuic":                   {j("tu", "ic://", uuid, ":qwerty@host.example.org:443"), uuid},
		"подписка в пути":        {"https://panel.example.org/sub/" + random[:16], random[:16]},
		"подписка с параметром": {"https://panel.example.org/api/v1/client/subscribe?token=" + hex32, hex32},
		"подписка для клиента":  {"clash://install-config?url=https%3A%2F%2Fpanel.example.org%2Fa8", "panel.example.org"},
	} {
		t.Run(name, func(t *testing.T) {
			text := "Начало. " + c.text + " Конец."
			found := Find(text)
			if len(found) == 0 {
				t.Fatal("секрет не найден")
			}
			covered := false
			for _, f := range found {
				if f.Kind == "" || strings.Contains(f.Kind, c.value) {
					t.Fatalf("вид секрета: %q", f.Kind)
				}
				covered = covered || strings.Contains(text[f.Start:f.End], strings.TrimSpace(c.value))
			}
			if !covered {
				t.Fatalf("находка не покрывает значение: %v", found)
			}
		})
	}
}

func TestIgnoresHarmlessText(t *testing.T) {
	for _, text := range []string{
		"Исправлено в коммите " + commit + ", откатили 1527c00",
		"auth fix, " + commit,
		"sourcegraph: см. " + commit,
		"Сессия " + uuid, "Заметка mk7q2zt4xwa9bn3c5vd6e", "sha256:" + hex32 + hex32,
		"Ключ берётся из ANTHROPIC_API_KEY", "export API_KEY=<API_KEY>", "API_KEY=", "API_KEY=$API_KEY", "token=${TOKEN}", "TOKEN={{ secrets.TOKEN }}", "PASSWORD=%PASSWORD%",
		"password=***", "password=xxxxxxxx", "password=changeme", "password=...", "api_key: YOUR_API_KEY", "api_key=your-api-key-here", `token: "<token>"`,
		`password = os.Getenv("DB_PASSWORD")`, "token = config.token", "const token = await getToken(user)", "token := r.Header.Get(name)", "password=None", "secret: true",
		"token: string", "password: required", "Токен: хранится в Keychain", "пароль: спросить у администратора", "max_tokens=4096", "token: 4096",
		"http://$USER:$PASS@proxy:3128", "https://<user>:<password>@host", "postgres://user:password@localhost/db", "git@github.com:team/project.git", "ssh://git@github.com/team/project.git",
		"Authorization: Bearer <token>", "Bearer-токен передаётся в заголовке", "схема Bearer authentication",
		"Ссылки vless:// и ss:// разбирает connection_link.go", "vless://<uuid>@<host>:443", "wss://host.example.org/socket",
		"https://example.org/docs/subscription/overview", "https://example.org/articles/15036540",
		"Файл начинается с -----BEGIN PRIV" + "ATE KEY-----", "main.go:120:15:cannot use", "127.0.0.1:8080", "12:30:45", "Платёжный сервис повторяет вебхук через 30 секунд",
		"cache key: handler_function_name", "primary_key=user_id", "user@example.org",
	} {
		if found := Find(text); len(found) > 0 {
			t.Errorf("%q: лишняя находка %v", text, found)
		}
	}
}

// Rules are compiled on first use, so a broken one would show up only in work.
func TestEveryRuleCompiles(t *testing.T) {
	if len(services()) < 200 {
		t.Fatalf("правил: %d", len(services()))
	}
	for _, r := range services() {
		r.compiled()
	}
}

// Measurements for the pull request. No limit in a test: the race detector on a slow
// computer makes this a hundred times slower.
func BenchmarkFind(b *testing.B) {
	text := strings.Repeat("Обработчик auth сверяет token и api key: файл internal/auth/session.go, secret и password не меняются. ", 80)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		Find(text)
	}
}

func TestMaskHidesEverySecret(t *testing.T) {
	text := "до password=Tr0ub4dor и " + j("https://ivan:", "Tr0ub4dor2@proxy.example.org/") + " после"
	got := Mask(text)
	if strings.Contains(got, "Tr0ub4dor") || !strings.HasPrefix(got, "до [скрыто: пароль] и [скрыто: ") || !strings.HasSuffix(got, " после") {
		t.Fatal(got)
	}
	if clean := "обычный текст"; Mask(clean) != clean {
		t.Fatal("ordinary text changed")
	}
}
