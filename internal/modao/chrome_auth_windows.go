//go:build windows

package modao

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

func defaultChromeUserDataDir() (string, error) {
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		localAppData = filepath.Join(home, "AppData", "Local")
	}
	return filepath.Join(localAppData, "Google", "Chrome", "User Data"), nil
}

// openSharedRead opens a file on Windows with full read/write/delete sharing so
// Chrome's live Cookies DB and LevelDB files can be snapshotted without closing Chrome.
func openSharedRead(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	const shareAll = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	handle, err := syscall.CreateFile(
		p,
		syscall.GENERIC_READ,
		shareAll,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

type winDataBlob struct {
	cbData uint32
	pbData *byte
}

func windowsDPAPIUnprotect(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, errors.New("DPAPI 密文为空")
	}
	crypt32 := syscall.NewLazyDLL("crypt32.dll")
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	unprotect := crypt32.NewProc("CryptUnprotectData")
	localFree := kernel32.NewProc("LocalFree")

	inBlob := winDataBlob{
		cbData: uint32(len(ciphertext)),
		pbData: &ciphertext[0],
	}
	var outBlob winDataBlob
	r, _, callErr := unprotect.Call(
		uintptr(unsafe.Pointer(&inBlob)),
		0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&outBlob)),
	)
	if r == 0 {
		return nil, fmt.Errorf("Windows DPAPI CryptUnprotectData 失败：%v", callErr)
	}
	defer localFree.Call(uintptr(unsafe.Pointer(outBlob.pbData)))
	out := make([]byte, outBlob.cbData)
	copy(out, unsafe.Slice(outBlob.pbData, outBlob.cbData))
	return out, nil
}

func newPlatformChromeDecryptor(_ context.Context, chromeDir string, stderr io.Writer) (chromeDecryptFn, string, error) {
	if stderr != nil {
		_, _ = fmt.Fprintln(stderr, "正在通过 Windows DPAPI 接口解密 Chrome Local State 密钥...")
	}
	state := readChromeLocalState(chromeDir)
	if state == nil || state.OSCrypt.EncryptedKey == "" {
		return nil, "", fmt.Errorf("未在 %s 找到 Chrome Local State 的 os_crypt.encrypted_key", chromeDir)
	}
	rawKey, err := base64.StdEncoding.DecodeString(state.OSCrypt.EncryptedKey)
	if err != nil {
		return nil, "", fmt.Errorf("解码 Chrome encrypted_key 失败：%w", err)
	}
	if !bytes.HasPrefix(rawKey, []byte("DPAPI")) {
		return nil, "", errors.New("Chrome encrypted_key 缺少 DPAPI 前缀")
	}
	masterKey, err := windowsDPAPIUnprotect(rawKey[5:])
	if err != nil {
		return nil, "", err
	}
	decrypt := func(hostKey string, encrypted []byte, metaVersion int) (string, error) {
		if bytes.HasPrefix(encrypted, []byte("v10")) || bytes.HasPrefix(encrypted, []byte("v11")) {
			plain, err := decryptChromeAES256GCM(masterKey, encrypted)
			if err != nil {
				return "", err
			}
			plain = stripChromiumV24DomainHash(hostKey, plain, metaVersion)
			return string(plain), nil
		}
		plain, err := windowsDPAPIUnprotect(encrypted)
		if err != nil {
			return "", err
		}
		plain = stripChromiumV24DomainHash(hostKey, plain, metaVersion)
		return string(plain), nil
	}
	return decrypt, "windows-dpapi", nil
}
