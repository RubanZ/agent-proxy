package memory

import (
	"cmp"
	"context"
	"net/url"
	"strings"

	"agentproxy.dev/core/internal/git"
)

// endpoint is the place where Git really goes. A project key forgets the port, the user, the
// letter case and ".git": this is right for grouping notes, but not for sending them, since
// each of these may mean another server or the folder of somebody else.
type endpoint struct {
	https                  bool
	user, host, port, path string
}

// The same servers also listen to SSH where only the port of HTTPS is open.
var port443 = map[string]string{"ssh.github.com": "github.com", "altssh.gitlab.com": "gitlab.com", "altssh.bitbucket.org": "bitbucket.org"}

// resolve returns nothing for folders and addresses that it does not understand.
func resolve(ctx context.Context, repo git.Repo, address string) (p endpoint, ok bool) {
	u, e := url.Parse(address)
	if !strings.Contains(address, "://") { // git@host:path
		user, rest, _ := strings.Cut(address, "@")
		host, path, found := strings.Cut(rest, ":")
		if !found {
			return p, false
		}
		p = endpoint{user: user, host: host, path: path}
	} else if e != nil || u.Host == "" || strings.ContainsAny(address, "?#") {
		return p, false
	} else if u.Scheme == "https" {
		// As it is written: the server decides what an encoded character means.
		_, rest, _ := strings.Cut(address, "://")
		_, path, _ := strings.Cut(rest, "/")
		return endpoint{https: true, host: strings.ToLower(u.Hostname()), port: cmp.Or(u.Port(), "443"), path: "/" + path}, true
	} else if u.Scheme == "ssh" {
		p = endpoint{user: u.User.Username(), host: u.Hostname(), port: u.Port(), path: u.Path}
		if strings.HasPrefix(p.path, "/~") { // Git sends it without the slash
			p.path = p.path[1:]
		}
	} else {
		return p, false
	}
	user, host, port, e := repo.SSHTarget(ctx, p.user, p.host, p.port)
	if e != nil {
		p.port = "unknown " + p.port // equal only to the same words, and never the usual one
		return p, true
	}
	p.user, p.host, p.port = user, host, port
	if name := port443[p.host]; name != "" && p.port == "443" {
		p.host, p.port = name, "22"
	}
	for _, name := range port443 {
		if p.host == name { // these do not tell apart a path from the root and from the home folder
			p.path = "/" + strings.TrimPrefix(p.path, "/")
		}
	}
	return p, true
}

// web is the address of the repository for a browser. For SSH it is certain only at the usual
// place: another port or user may belong to another server or to another person.
func (p endpoint) web() (address string, certain bool) {
	host, path := p.host, strings.TrimPrefix(p.path, "/")
	if strings.Contains(host, ":") { // IPv6
		host = "[" + host + "]"
	}
	if p.https {
		if p.port != "443" {
			host += ":" + p.port
		}
		return "https://" + host + p.path, true
	}
	if part := strings.Split(path, "/"); host == "ssh.dev.azure.com" && len(part) == 4 && part[0] == "v3" {
		host, path = "dev.azure.com", part[1]+"/"+part[2]+"/_git/"+part[3]
	}
	return "https://" + host + (&url.URL{Path: "/" + path}).EscapedPath(), p.port == "22" && p.user == "git"
}

// sameRepository tells whether two addresses surely lead to one repository. In doubt it says
// no: then the person connects the real address, and sees what is known about it.
func sameRepository(ctx context.Context, repo git.Repo, a, b string) bool {
	if a == b {
		return true
	}
	one, ok := resolve(ctx, repo, a)
	two, ok2 := resolve(ctx, repo, b)
	if !ok || !ok2 {
		return false
	}
	if one.https == two.https {
		return one == two
	}
	address, certain := one.web()
	other, certain2 := two.web()
	return certain && certain2 && address == other
}
