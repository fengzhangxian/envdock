//go:build darwin

package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
)

const (
	darwinKeychainService = "com.envdock.masterkey"
	darwinCipherMagic     = "EDK1"
)

var (
	darwinMasterKeyMu sync.Mutex
	darwinMasterKey   []byte
)

func darwinKeychainAccount() string {
	if u, err := user.Current(); err == nil && strings.TrimSpace(u.Username) != "" {
		return strings.TrimSpace(u.Username)
	}
	if v := strings.TrimSpace(os.Getenv("USER")); v != "" {
		return v
	}
	return "envdock"
}

func loadOrCreateDarwinMasterKey() ([]byte, error) {
	darwinMasterKeyMu.Lock()
	defer darwinMasterKeyMu.Unlock()
	if len(darwinMasterKey) == 32 {
		return darwinMasterKey, nil
	}

	account := darwinKeychainAccount()
	if out, err := exec.Command("/usr/bin/security", "find-generic-password",
		"-s", darwinKeychainService, "-a", account, "-w").Output(); err == nil {
		raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
		if decErr == nil && len(raw) == 32 {
			darwinMasterKey = raw
			return darwinMasterKey, nil
		}
	}

	// Generate a fresh 256-bit key and store it in the user's macOS login Keychain.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate macOS Keychain master key: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key)
	cmd := exec.Command("/usr/bin/security", "add-generic-password",
		"-U", "-s", darwinKeychainService, "-a", account, "-l", "EnvDock Master Key", "-w", encoded)
	if err := cmd.Run(); err != nil {
		// Headless/CI fallback: persist a user-only 0600 key file under Application Support.
		fallbackKey, fbErr := loadOrCreateFallbackKeyFile(key)
		if fbErr != nil {
			return nil, fmt.Errorf("store master key in macOS Keychain: %w", err)
		}
		darwinMasterKey = fallbackKey
		return darwinMasterKey, nil
	}
	darwinMasterKey = key
	return darwinMasterKey, nil
}

func loadOrCreateFallbackKeyFile(candidate []byte) ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil, errors.New("cannot locate user home directory")
	}
	dir := filepath.Join(home, "Library", "Application Support", "EnvDock")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(dir, ".masterkey")
	if raw, err := os.ReadFile(keyPath); err == nil {
		decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if decErr == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	encoded := base64.StdEncoding.EncodeToString(candidate)
	if err := os.WriteFile(keyPath, []byte(encoded), 0600); err != nil {
		return nil, err
	}
	return candidate, nil
}

func protectSecret(plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, nil
	}
	key, err := loadOrCreateDarwinMasterKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(darwinCipherMagic)+len(nonce)+len(plaintext)+gcm.Overhead())
	out = append(out, darwinCipherMagic...)
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, plaintext, []byte(darwinKeychainService))
	return out, nil
}

func unprotectSecret(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, nil
	}
	if !bytes.HasPrefix(ciphertext, []byte(darwinCipherMagic)) {
		return nil, errors.New("unrecognized macOS encrypted credential format")
	}
	key, err := loadOrCreateDarwinMasterKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	body := ciphertext[len(darwinCipherMagic):]
	if len(body) < gcm.NonceSize() {
		return nil, errors.New("truncated macOS encrypted credential")
	}
	nonce := body[:gcm.NonceSize()]
	sealed := body[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, sealed, []byte(darwinKeychainService))
	if err != nil {
		return nil, fmt.Errorf("decrypt credential with macOS Keychain key: %w", err)
	}
	return plaintext, nil
}

func publishBackup(source, destination string) error {
	if err := os.Rename(source, destination); err != nil {
		return &os.LinkError{Op: "publish backup", Old: source, New: destination, Err: err}
	}
	return nil
}
