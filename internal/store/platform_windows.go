package store

import (
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func protectSecret(plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, nil
	}
	if uint64(len(plaintext)) > math.MaxUint32 {
		return nil, errors.New("credential is too large")
	}
	input := windows.DataBlob{Size: uint32(len(plaintext)), Data: &plaintext[0]}
	var output windows.DataBlob
	// Omitting CRYPTPROTECT_LOCAL_MACHINE binds the blob to the current Windows user.
	err := windows.CryptProtectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output)
	runtime.KeepAlive(plaintext)
	if err != nil {
		return nil, fmt.Errorf("protect credential with DPAPI: %w", err)
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(output.Data))))
	return append([]byte(nil), unsafe.Slice(output.Data, output.Size)...), nil
}

func unprotectSecret(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, nil
	}
	if uint64(len(ciphertext)) > math.MaxUint32 {
		return nil, errors.New("encrypted credential is too large")
	}
	input := windows.DataBlob{Size: uint32(len(ciphertext)), Data: &ciphertext[0]}
	var output windows.DataBlob
	err := windows.CryptUnprotectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output)
	runtime.KeepAlive(ciphertext)
	if err != nil {
		return nil, fmt.Errorf("unprotect credential with DPAPI: %w", err)
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(output.Data))))
	plaintext := unsafe.Slice(output.Data, output.Size)
	defer clear(plaintext)
	return append([]byte(nil), plaintext...), nil
}

func publishBackup(source, destination string) error {
	// Moving a prepared file in the same directory publishes it atomically. The
	// save dialog has already confirmed replacing an existing file; copying
	// across volumes is still not allowed.
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH|windows.MOVEFILE_REPLACE_EXISTING); err != nil {
		return &os.LinkError{Op: "publish backup", Old: source, New: destination, Err: err}
	}
	return nil
}
