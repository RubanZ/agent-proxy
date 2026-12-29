//go:build windows

package platform

import (
	"errors"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"unsafe"
)

func userSID() (*windows.SID, error) {
	t, e := windows.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		return nil, e
	}
	return t.User.Sid, nil
}
func privateSD() (*windows.SECURITY_DESCRIPTOR, error) {
	sid, e := userSID()
	if e != nil {
		return nil, e
	}
	return windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;OICI;FA;;;" + sid.String() + ")(A;OICI;FA;;;SY)")
}
func CheckPrivateDir(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("путь данных должен быть абсолютным")
	}
	sid, e := userSID()
	if e != nil {
		return e
	}
	// Create the leaf with its final owner and protected DACL atomically. Creating
	// with inherited defaults and securing afterward races concurrent clients.
	if _, e = os.Lstat(path); os.IsNotExist(e) {
		if e = os.MkdirAll(filepath.Dir(path), 0700); e != nil {
			return e
		}
		sd, e := privateSD()
		if e != nil {
			return e
		}
		p, e := windows.UTF16PtrFromString(path)
		if e != nil {
			return e
		}
		sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
		if e = windows.CreateDirectory(p, &sa); e != nil && e != windows.ERROR_ALREADY_EXISTS && e != windows.ERROR_FILE_EXISTS {
			return e
		}
	} else if e != nil {
		return e
	}
	i, e := os.Lstat(path)
	if e != nil || !i.IsDir() || i.Mode()&os.ModeSymlink != 0 {
		return errors.New("небезопасный каталог данных")
	}
	sd, e := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if e != nil {
		return e
	}
	owner, _, e := sd.Owner()
	if e != nil || !owner.Equals(sid) {
		return errors.New("каталог должен принадлежать текущему пользователю")
	}
	acl, _, e := sd.DACL()
	if e != nil || acl == nil {
		return errors.New("нет приватной DACL")
	}
	for n := uint32(0); n < uint32(acl.AceCount); n++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if e = windows.GetAce(acl, n, &ace); e != nil {
			return e
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE && ace.Header.AceType != windows.ACCESS_DENIED_ACE_TYPE {
			return errors.New("неподдерживаемая DACL; нужен приватный каталог")
		}
		as := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE && !as.Equals(sid) && as.String() != "S-1-5-18" {
			return errors.New("DACL допускает другого пользователя; используйте новый приватный каталог")
		}
	}
	return nil
}
func Lock(path string) (*os.File, error) {
	p, e := windows.UTF16PtrFromString(path)
	if e != nil {
		return nil, e
	}
	h, e := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if e != nil {
		return nil, errors.New("ядро уже запущено или каталог недоступен")
	}
	return os.NewFile(uintptr(h), path), nil
}
