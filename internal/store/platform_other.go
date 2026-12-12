//go:build !windows && !darwin

package store

import (
	"errors"
	"os"
)

var errDPAPIUnavailable = errors.New("credential protection requires Windows DPAPI")

func protectSecret(plaintext []byte) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, nil
	}
	return nil, errDPAPIUnavailable
}

func unprotectSecret(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) == 0 {
		return nil, nil
	}
	return nil, errDPAPIUnavailable
}

func publishBackup(source, destination string) error {
	return os.Link(source, destination)
}
