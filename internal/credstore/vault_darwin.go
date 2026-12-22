//go:build darwin && !ios

package credstore

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	errSecItemNotFound       int32 = -25300
	errSecDuplicateItem      int32 = -25299
	errSecUserCanceled       int32 = -128
	errSecMissingEntitlement int32 = -34018

	cfStringEncodingUTF8 uintptr = 0x08000100
)

type darwinDPVault struct {
	service string
}

// NewDarwinDataProtectionVault returns a macOS Vault that exclusively uses the
// Data Protection Keychain (kSecUseDataProtectionKeychain = kCFBooleanTrue) on
// every Get, Create, and Delete operation, never touching the legacy login
// keychain.
func NewDarwinDataProtectionVault(service string) Vault {
	return &darwinDPVault{service: strings.TrimSpace(service)}
}

func (v *darwinDPVault) Mode() ProtectionMode { return ModeKeychainDataProtection }

type darwinSecurityAPI struct {
	err error

	// CoreFoundation functions
	cfRelease                     uintptr
	cfGetRetainCount              uintptr
	cfDictCreateMutable           uintptr
	cfDictSetValue                uintptr
	cfStringCreateWithBytes       uintptr
	cfStringGetLength             uintptr
	cfStringGetMaxSizeForEncoding uintptr
	cfStringGetCString            uintptr
	cfDataCreateMutable           uintptr
	cfDataAppendBytes             uintptr
	cfDataGetLength               uintptr
	cfDataGetBytePtr              uintptr
	cfDataGetMutableBytePtr       uintptr
	mallocSize                    uintptr

	// CoreFoundation constants
	cfKeyCallBacks   uintptr
	cfValueCallBacks uintptr
	cfBooleanTrue    uintptr

	// Security functions
	secItemCopyMatching      uintptr
	secItemAdd               uintptr
	secItemDelete            uintptr
	secCopyErrorMessageStr   uintptr

	// Security constants (CFStringRef)
	kSecClass                                     uintptr
	kSecClassGenericPassword                      uintptr
	kSecAttrService                               uintptr
	kSecAttrAccount                               uintptr
	kSecAttrLabel                                 uintptr
	kSecValueData                                 uintptr
	kSecReturnData                                uintptr
	kSecMatchLimit                                uintptr
	kSecMatchLimitOne                             uintptr
	kSecUseDataProtectionKeychain                 uintptr
	kSecAttrAccessible                            uintptr
	kSecAttrAccessibleAfterFirstUnlockThisDevOnly uintptr
}

var loadDarwinSecurity = sync.OnceValue(func() *darwinSecurityAPI {
	cfLib, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return &darwinSecurityAPI{err: fmt.Errorf("credstore: load CoreFoundation: %w", err)}
	}
	secLib, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return &darwinSecurityAPI{err: fmt.Errorf("credstore: load Security: %w", err)}
	}

	var firstErr error
	sym := func(lib uintptr, name string) uintptr {
		p, e := purego.Dlsym(lib, name)
		if e != nil && firstErr == nil {
			firstErr = fmt.Errorf("credstore: dlsym %s: %w", name, e)
		}
		return p
	}
	cfConst := func(lib uintptr, name string) uintptr {
		p := sym(lib, name)
		if p == 0 {
			return 0
		}
		return **(**uintptr)(unsafe.Pointer(&p))
	}

	api := &darwinSecurityAPI{
		cfRelease:                     sym(cfLib, "CFRelease"),
		cfGetRetainCount:              sym(cfLib, "CFGetRetainCount"),
		cfDictCreateMutable:           sym(cfLib, "CFDictionaryCreateMutable"),
		cfDictSetValue:                sym(cfLib, "CFDictionarySetValue"),
		cfStringCreateWithBytes:       sym(cfLib, "CFStringCreateWithBytes"),
		cfStringGetLength:             sym(cfLib, "CFStringGetLength"),
		cfStringGetMaxSizeForEncoding: sym(cfLib, "CFStringGetMaximumSizeForEncoding"),
		cfStringGetCString:            sym(cfLib, "CFStringGetCString"),
		cfDataCreateMutable:           sym(cfLib, "CFDataCreateMutable"),
		cfDataAppendBytes:             sym(cfLib, "CFDataAppendBytes"),
		cfDataGetLength:               sym(cfLib, "CFDataGetLength"),
		cfDataGetBytePtr:              sym(cfLib, "CFDataGetBytePtr"),
		cfDataGetMutableBytePtr:       sym(cfLib, "CFDataGetMutableBytePtr"),
		mallocSize:                    sym(purego.RTLD_DEFAULT, "malloc_size"),

		cfKeyCallBacks:   sym(cfLib, "kCFTypeDictionaryKeyCallBacks"),
		cfValueCallBacks: sym(cfLib, "kCFTypeDictionaryValueCallBacks"),
		cfBooleanTrue:    cfConst(cfLib, "kCFBooleanTrue"),

		secItemCopyMatching:    sym(secLib, "SecItemCopyMatching"),
		secItemAdd:             sym(secLib, "SecItemAdd"),
		secItemDelete:          sym(secLib, "SecItemDelete"),
		secCopyErrorMessageStr: sym(secLib, "SecCopyErrorMessageString"),

		kSecClass:                                     cfConst(secLib, "kSecClass"),
		kSecClassGenericPassword:                      cfConst(secLib, "kSecClassGenericPassword"),
		kSecAttrService:                               cfConst(secLib, "kSecAttrService"),
		kSecAttrAccount:                               cfConst(secLib, "kSecAttrAccount"),
		kSecAttrLabel:                                 cfConst(secLib, "kSecAttrLabel"),
		kSecValueData:                                 cfConst(secLib, "kSecValueData"),
		kSecReturnData:                                cfConst(secLib, "kSecReturnData"),
		kSecMatchLimit:                                cfConst(secLib, "kSecMatchLimit"),
		kSecMatchLimitOne:                             cfConst(secLib, "kSecMatchLimitOne"),
		kSecUseDataProtectionKeychain:                 cfConst(secLib, "kSecUseDataProtectionKeychain"),
		kSecAttrAccessible:                            cfConst(secLib, "kSecAttrAccessible"),
		kSecAttrAccessibleAfterFirstUnlockThisDevOnly: cfConst(secLib, "kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly"),
	}
	if firstErr != nil {
		api.err = firstErr
	}
	return api
})

func (api *darwinSecurityAPI) release(ref uintptr) {
	if ref != 0 {
		purego.SyscallN(api.cfRelease, ref)
	}
}

func (api *darwinSecurityAPI) cfString(s string) uintptr {
	b := []byte(s)
	var ptr uintptr
	if len(b) > 0 {
		ptr = uintptr(unsafe.Pointer(&b[0]))
	}
	ref, _, _ := purego.SyscallN(api.cfStringCreateWithBytes, 0, ptr, uintptr(len(b)), cfStringEncodingUTF8, 0)
	runtime.KeepAlive(b)
	return ref
}

func (api *darwinSecurityAPI) goString(cfStr uintptr) string {
	if cfStr == 0 {
		return ""
	}
	length, _, _ := purego.SyscallN(api.cfStringGetLength, cfStr)
	maxSize, _, _ := purego.SyscallN(api.cfStringGetMaxSizeForEncoding, length, cfStringEncodingUTF8)
	buf := make([]byte, maxSize+1)
	ok, _, _ := purego.SyscallN(api.cfStringGetCString, cfStr, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), cfStringEncodingUTF8)
	runtime.KeepAlive(buf)
	if ok == 0 {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

func (api *darwinSecurityAPI) newMutableData(src []byte) uintptr {
	d, _, _ := purego.SyscallN(api.cfDataCreateMutable, 0, uintptr(len(src)))
	if d == 0 {
		return 0
	}
	if len(src) > 0 {
		purego.SyscallN(api.cfDataAppendBytes, d, uintptr(unsafe.Pointer(&src[0])), uintptr(len(src)))
		runtime.KeepAlive(src)
	}
	return d
}

func (api *darwinSecurityAPI) wipeMutableData(d uintptr) {
	if d == 0 {
		return
	}
	n, _, _ := purego.SyscallN(api.cfDataGetLength, d)
	if n == 0 {
		return
	}
	p, _, _ := purego.SyscallN(api.cfDataGetMutableBytePtr, d)
	if p == 0 {
		return
	}
	clear(unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), n))
}

func (api *darwinSecurityAPI) wipeReadData(d uintptr) {
	if d == 0 {
		return
	}
	if rc, _, _ := purego.SyscallN(api.cfGetRetainCount, d); rc != 1 {
		return
	}
	n, _, _ := purego.SyscallN(api.cfDataGetLength, d)
	p, _, _ := purego.SyscallN(api.cfDataGetBytePtr, d)
	if n == 0 || p == 0 {
		return
	}
	size, _, _ := purego.SyscallN(api.mallocSize, d)
	if size > 0 && p >= d && p-d <= size && n <= size-(p-d) {
		clear(unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), n))
	}
}

func (api *darwinSecurityAPI) newDataProtectionQuery(service, key string) (uintptr, error) {
	dict, _, _ := purego.SyscallN(api.cfDictCreateMutable, 0, 8, api.cfKeyCallBacks, api.cfValueCallBacks)
	if dict == 0 {
		return 0, errors.New("credstore: CFDictionaryCreateMutable failed")
	}
	cfSvc := api.cfString(service)
	cfAcc := api.cfString(key)
	if cfSvc == 0 || cfAcc == 0 {
		api.release(cfSvc)
		api.release(cfAcc)
		api.release(dict)
		return 0, errors.New("credstore: CFStringCreateWithBytes failed")
	}
	purego.SyscallN(api.cfDictSetValue, dict, api.kSecClass, api.kSecClassGenericPassword)
	purego.SyscallN(api.cfDictSetValue, dict, api.kSecAttrService, cfSvc)
	purego.SyscallN(api.cfDictSetValue, dict, api.kSecAttrAccount, cfAcc)
	// Always restrict every operation strictly to the Data Protection Keychain.
	purego.SyscallN(api.cfDictSetValue, dict, api.kSecUseDataProtectionKeychain, api.cfBooleanTrue)
	api.release(cfSvc)
	api.release(cfAcc)
	return dict, nil
}

func (api *darwinSecurityAPI) mapStatus(op string, raw uintptr) error {
	status := int32(uint32(raw))
	switch status {
	case 0:
		return nil
	case errSecMissingEntitlement:
		return fmt.Errorf("%w: data protection keychain missing entitlement (OSStatus %d)", errors.ErrUnsupported, status)
	case errSecItemNotFound:
		return ErrSecretNotFound
	case errSecDuplicateItem:
		return ErrAlreadyExists
	case errSecUserCanceled:
		return ErrSecretCanceled
	}
	msg := ""
	if cfMsg, _, _ := purego.SyscallN(api.secCopyErrorMessageStr, uintptr(status), 0); cfMsg != 0 {
		msg = api.goString(cfMsg)
		api.release(cfMsg)
	}
	if msg == "" {
		msg = "unknown error"
	}
	return fmt.Errorf("credstore: keychain %s: %s (OSStatus %d)", op, msg, status)
}

func (v *darwinDPVault) validateNames(key string) error {
	if v.service == "" || strings.ContainsRune(v.service, 0) {
		return errors.New("credstore: invalid darwin keychain service name")
	}
	if key == "" || strings.ContainsRune(key, 0) {
		return errors.New("credstore: invalid darwin keychain key name")
	}
	return nil
}

func (v *darwinDPVault) Get(key string) ([]byte, error) {
	if err := v.validateNames(key); err != nil {
		return nil, err
	}
	api := loadDarwinSecurity()
	if api.err != nil {
		return nil, api.err
	}
	q, err := api.newDataProtectionQuery(v.service, key)
	if err != nil {
		return nil, err
	}
	defer api.release(q)

	purego.SyscallN(api.cfDictSetValue, q, api.kSecReturnData, api.cfBooleanTrue)
	purego.SyscallN(api.cfDictSetValue, q, api.kSecMatchLimit, api.kSecMatchLimitOne)

	var out uintptr
	r, _, _ := purego.SyscallN(api.secItemCopyMatching, q, uintptr(unsafe.Pointer(&out)))
	if err := api.mapStatus("read", r); err != nil {
		api.release(out)
		return nil, err
	}
	if out == 0 {
		return nil, errors.New("credstore: keychain read returned empty result")
	}
	defer func() {
		api.wipeReadData(out)
		api.release(out)
	}()

	n, _, _ := purego.SyscallN(api.cfDataGetLength, out)
	if n == 0 {
		return []byte{}, nil
	}
	p, _, _ := purego.SyscallN(api.cfDataGetBytePtr, out)
	if p == 0 {
		return nil, errors.New("credstore: keychain read returned nil buffer")
	}
	cp := make([]byte, n)
	copy(cp, unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), n))
	return cp, nil
}

func (v *darwinDPVault) Create(key string, value []byte) error {
	if err := v.validateNames(key); err != nil {
		return err
	}
	api := loadDarwinSecurity()
	if api.err != nil {
		return api.err
	}
	q, err := api.newDataProtectionQuery(v.service, key)
	if err != nil {
		return err
	}
	defer api.release(q)

	cfLabel := api.cfString(v.service)
	if cfLabel == 0 {
		return errors.New("credstore: CFStringCreateWithBytes failed")
	}
	defer api.release(cfLabel)

	cfData := api.newMutableData(value)
	if cfData == 0 {
		return errors.New("credstore: CFDataCreateMutable failed")
	}
	defer func() {
		api.wipeMutableData(cfData)
		api.release(cfData)
	}()

	purego.SyscallN(api.cfDictSetValue, q, api.kSecValueData, cfData)
	purego.SyscallN(api.cfDictSetValue, q, api.kSecAttrLabel, cfLabel)
	purego.SyscallN(api.cfDictSetValue, q, api.kSecAttrAccessible, api.kSecAttrAccessibleAfterFirstUnlockThisDevOnly)

	r, _, _ := purego.SyscallN(api.secItemAdd, q, 0)
	return api.mapStatus("add", r)
}

func (v *darwinDPVault) Delete(key string) error {
	if err := v.validateNames(key); err != nil {
		return err
	}
	api := loadDarwinSecurity()
	if api.err != nil {
		return api.err
	}
	q, err := api.newDataProtectionQuery(v.service, key)
	if err != nil {
		return err
	}
	defer api.release(q)

	r, _, _ := purego.SyscallN(api.secItemDelete, q)
	if err := api.mapStatus("delete", r); err != nil && !errors.Is(err, ErrSecretNotFound) {
		return err
	}
	return nil
}
