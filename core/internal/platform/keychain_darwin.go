//go:build darwin && cgo

package platform

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>
#include <string.h>
static CFMutableDictionaryRef query(const char *account) {
 CFMutableDictionaryRef q=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 CFStringRef a=CFStringCreateWithCString(NULL,account,kCFStringEncodingUTF8);
 CFDictionarySetValue(q,kSecClass,kSecClassGenericPassword);
 CFDictionarySetValue(q,kSecAttrService,CFSTR("dev.agentproxy.dev.proxy"));
 CFDictionarySetValue(q,kSecAttrAccount,a);CFRelease(a);return q;
}
static int keyPut(const char *account,const char *data,int n) {
 CFMutableDictionaryRef q=query(account);CFDataRef d=CFDataCreate(NULL,(const UInt8 *)data,n);
 CFMutableDictionaryRef attrs=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 CFDictionarySetValue(attrs,kSecValueData,d);OSStatus status=SecItemUpdate(q,attrs);
 if(status==errSecItemNotFound){CFDictionarySetValue(q,kSecValueData,d);CFDictionarySetValue(q,kSecAttrAccessible,kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly);status=SecItemAdd(q,NULL);}
 CFRelease(attrs);CFRelease(d);CFRelease(q);return status;
}
static int keyGet(const char *account,char **out,int *n) {
 CFMutableDictionaryRef q=query(account);CFDictionarySetValue(q,kSecReturnData,kCFBooleanTrue);
 CFDictionarySetValue(q,kSecMatchLimit,kSecMatchLimitOne);CFTypeRef result=NULL;OSStatus status=SecItemCopyMatching(q,&result);CFRelease(q);
 if(status==errSecSuccess){*n=(int)CFDataGetLength((CFDataRef)result);*out=malloc(*n);memcpy(*out,CFDataGetBytePtr((CFDataRef)result),*n);CFRelease(result);}return status;
}
static int keyDelete(const char *account){CFMutableDictionaryRef q=query(account);OSStatus status=SecItemDelete(q);CFRelease(q);return status;}
*/
import "C"
import (
	"agentproxy.dev/core/internal/engine"
	"encoding/json"
	"errors"
	"unsafe"
)

func ReadSecret(id string) (engine.Credentials, error) {
	a := C.CString(id)
	defer C.free(unsafe.Pointer(a))
	var data *C.char
	var n C.int
	status := C.keyGet(a, &data, &n)
	if status == -25300 {
		return engine.Credentials{}, nil
	}
	if status != 0 {
		return engine.Credentials{}, errors.New("Keychain недоступен; запуск запрещён")
	}
	defer C.free(unsafe.Pointer(data))
	var c engine.Credentials
	e := json.Unmarshal(C.GoBytes(unsafe.Pointer(data), n), &c)
	return c, e
}
func WriteSecret(id string, c engine.Credentials) error {
	if !engine.ValidID(id) {
		return errors.New("неверный ID")
	}
	b, e := json.Marshal(c)
	if e != nil {
		return e
	}
	a := C.CString(id)
	defer C.free(unsafe.Pointer(a))
	data := C.CBytes(b)
	defer C.free(data)
	if C.keyPut(a, (*C.char)(data), C.int(len(b))) != 0 {
		return errors.New("не удалось сохранить секрет в Keychain")
	}
	return nil
}
func DeleteSecret(id string) error {
	a := C.CString(id)
	defer C.free(unsafe.Pointer(a))
	s := C.keyDelete(a)
	if s != 0 && s != -25300 {
		return errors.New("не удалось удалить секрет из Keychain")
	}
	return nil
}
