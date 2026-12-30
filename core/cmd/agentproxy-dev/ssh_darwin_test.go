package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSSHEnvironment(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, override := range []string{"", "GIT_SSH=/opt/custom/ssh", "GIT_SSH_COMMAND=ssh -F config"} {
		env := []string{"PATH=/usr/bin:/bin", "SSH_AUTH_SOCK=/tmp/example.sock"}
		if override != "" {
			env = append(env, override)
		}
		env, cleanup, err := sshEnvironment(env, self)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		dir, path, ok := strings.Cut(strings.TrimPrefix(env[0], "PATH="), ":")
		shim := filepath.Join(dir, "ssh")
		if !ok || path != "/usr/bin:/bin" || len(env) != 3 || env[1] != "SSH_AUTH_SOCK=/tmp/example.sock" {
			t.Fatalf("unexpected environment %v", env)
		}
		if override == "" {
			override = "GIT_SSH=" + shim
		}
		if env[2] != override {
			t.Fatalf("wrong Git executable: %q", env[2])
		}
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm()&0077 != 0 {
			t.Fatal("shim directory must be private")
		}
		if dest, err := os.Readlink(shim); err != nil || dest != self {
			t.Fatal("incorrect ssh shim")
		}
		cleanup()
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatal("ssh shim persisted after session")
		}
	}
}

func TestSSHTargetFromOpenSSH(t *testing.T) {
	config := filepath.Join(t.TempDir(), "ssh config")
	if err := os.WriteFile(config, []byte("Host work\n HostName git.example.org\n Port 2222\nHost jump\n ProxyJump relay.example.org\nHost custom\n ProxyCommand /usr/bin/false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"git@work", "git-upload-pack 'project.git'"}, "git.example.org:2222"},
		{[]string{"-p", "443", "work"}, "git.example.org:443"},
		{[]string{"example.org"}, "example.org:22"},
		{[]string{"2001:db8::17"}, "[2001:db8::17]:22"},
		{[]string{"jump"}, ""}, {[]string{"custom"}, ""}, {[]string{"-p", "65536", "work"}, ""},
	} {
		got, err := sshTarget(append([]string{"-F", config}, tc.args...))
		if (err == nil) != (tc.want != "") || got != tc.want {
			t.Errorf("%v: got %q %v, want %q", tc.args, got, err, tc.want)
		}
	}
}
