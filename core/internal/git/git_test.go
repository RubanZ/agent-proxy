package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Addresses must agree with Git itself, whatever rules the user has.
func TestAddressesAreThoseOfGit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	config := filepath.Join(t.TempDir(), "config")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	const address = "https://github.com/Team/Notes.git"
	for name, rules := range map[string]string{
		"no rules":             "",
		"ssh":                  "[url \"git@github.com:\"]\n\tinsteadOf = https://github.com/\n",
		"only for push":        "[url \"git@github.com:\"]\n\tpushInsteadOf = https://github.com/\n",
		"the longest wins":     "[url \"ssh://a/\"]\n\tinsteadOf = https://github.com/Team/\n[url \"ssh://b/\"]\n\tinsteadOf = https://github.com/\n\tpushInsteadOf = https://\n",
		"several in one place": "[url \"ssh://a/\"]\n\tinsteadOf = gh:\n\tinsteadOf = https://github.com/\n\tpushInsteadOf = nothing\n",
		"everything":           "[url \"ssh://a/?\"]\n\tinsteadOf = \"\"\n",
		"another case":         "[URL \"ssh://a/\"]\n\tINSTEADOF = https://github.com/\n\tinsteadOf = HTTPS://GITHUB.COM/Team\n",
	} {
		if e := os.WriteFile(config, []byte(rules), 0600); e != nil {
			t.Fatal(e)
		}
		r := Repo{Dir: dir}
		read, write, e := r.Addresses(context.Background(), address) // works before the repository exists
		if e == nil {
			e = r.Init(context.Background())
		}
		if e == nil {
			_, e = r.Run(context.Background(), nil, "config", "remote.x.url", address)
		}
		if e != nil {
			t.Fatal(e)
		}
		want := func(args ...string) string {
			out, e := r.Run(context.Background(), nil, append([]string{"remote", "get-url"}, args...)...)
			if e != nil {
				t.Fatal(e)
			}
			return strings.TrimSpace(out)
		}
		if read != want("x") || write != want("--push", "x") {
			t.Errorf("%s: %s and %s, Git goes to %s and %s", name, read, write, want("x"), want("--push", "x"))
		}
		// Once fixed, the address does not depend on the rules any more.
		fixed, server := r.At(address)
		out, e := fixed.Run(context.Background(), nil, "ls-remote", "--get-url", server)
		if e != nil || strings.TrimSpace(out) != address || fixed.Protocols != "https" {
			t.Errorf("%s: fixed as %s %s %v", name, out, fixed.Protocols, e)
		}
	}
}
