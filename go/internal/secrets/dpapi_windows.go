//go:build windows

package secrets

import (
	"encoding/base64"
	"errors"
	"syscall"
	"unsafe"
)

var (
	crypt32            = syscall.NewLazyDLL("crypt32.dll")
	procCryptProtect   = crypt32.NewProc("CryptProtectData")
	procCryptUnprotect = crypt32.NewProc("CryptUnprotectData")
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procLocalFree      = kernel32.NewProc("LocalFree")
)

type dataBlob struct {
	size uint32
	data *byte
}

func isWindows() bool { return true }

func newBlob(raw []byte) (dataBlob, []byte) {
	if len(raw) == 0 {
		return dataBlob{}, nil
	}
	buffer := make([]byte, len(raw))
	copy(buffer, raw)
	return dataBlob{size: uint32(len(buffer)), data: &buffer[0]}, buffer
}

// Protect encrypts a value with CryptProtectData (current user scope).
func Protect(value string) (string, error) {
	source, keep := newBlob([]byte(value))
	var output dataBlob
	description, _ := syscall.UTF16PtrFromString("Bot Manager AI provider")
	result, _, err := procCryptProtect.Call(
		uintptr(unsafe.Pointer(&source)),
		uintptr(unsafe.Pointer(description)),
		0, 0, 0, 0,
		uintptr(unsafe.Pointer(&output)),
	)
	_ = keep
	if result == 0 {
		if err != nil && err != syscall.Errno(0) {
			return "", err
		}
		return "", errors.New("CryptProtectData failed")
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(output.data)))
	raw := unsafe.Slice(output.data, output.size)
	return base64.StdEncoding.EncodeToString(raw), nil
}

// Unprotect decrypts a DPAPI blob.
func Unprotect(encoded string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	source, keep := newBlob(raw)
	var output dataBlob
	result, _, callErr := procCryptUnprotect.Call(
		uintptr(unsafe.Pointer(&source)),
		0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&output)),
	)
	_ = keep
	if result == 0 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return "", callErr
		}
		return "", errors.New("CryptUnprotectData failed")
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(output.data)))
	return string(unsafe.Slice(output.data, output.size)), nil
}
