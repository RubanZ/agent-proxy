//go:build !windows

package platform

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func CheckPrivateDir(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("путь данных должен быть абсолютным")
	}
	if e := os.MkdirAll(path, 0700); e != nil {
		return e
	}
	i, e := os.Lstat(path)
	if e != nil {
		return e
	}
	st, ok := i.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() || !i.IsDir() || i.Mode()&os.ModeSymlink != 0 || i.Mode().Perm()&0077 != 0 {
		return errors.New("небезопасный каталог данных: нужны свой пользователь, 0700, без symlink")
	}
	return nil
}
func Lock(path string) (*os.File, error) {
	fd, e := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, e
	}
	f := os.NewFile(uintptr(fd), path)
	if e = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, errors.New("ядро уже запущено")
	}
	return f, nil
}
