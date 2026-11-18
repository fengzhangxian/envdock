package winsys

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runKey       = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValueName = "EnvDock"
)

// Autostart reports whether the current user's Run key contains an EnvDock
// command. An absent entry is disabled.
func Autostart() (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open current-user autostart key: %w", err)
	}
	defer key.Close()
	command, _, err := key.GetStringValue(runValueName)
	if errors.Is(err, registry.ErrNotExist) || errors.Is(err, registry.ErrUnexpectedType) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read EnvDock autostart: %w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("find EnvDock executable: %w", err)
	}
	return autostartMatches(command, exe), nil
}

func autostartMatches(command, exe string) bool {
	args, err := windows.DecomposeCommandLine(strings.TrimSpace(command))
	return err == nil && len(args) == 1 && filepath.IsAbs(args[0]) && strings.EqualFold(filepath.Clean(args[0]), filepath.Clean(exe))
}

// SetAutostart registers or removes the current user's EnvDock Run entry.
func SetAutostart(enable bool) error {
	var key registry.Key
	var command string
	var err error
	if enable {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("find EnvDock executable: %w", err)
		}
		command, err = autostartCommand(exe)
		if err != nil {
			return err
		}
		key, _, err = registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("open current-user autostart key for writing: %w", err)
		}
	} else {
		key, err = registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("open current-user autostart key for writing: %w", err)
		}
	}
	defer key.Close()
	if enable {
		err = key.SetStringValue(runValueName, command)
	} else {
		err = key.DeleteValue(runValueName)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("update EnvDock autostart: %w", err)
	}
	return nil
}

func autostartCommand(exe string) (string, error) {
	command := `"` + exe + `"`
	units, err := windows.UTF16FromString(command)
	if err != nil {
		return "", fmt.Errorf("encode EnvDock autostart command: %w", err)
	}
	// Windows documents a 260-character command line limit for Run values.
	if len(units)-1 > 260 {
		return "", errors.New("EnvDock executable path exceeds the Windows autostart command-line limit")
	}
	return command, nil
}

// OpenURL opens an absolute, credential-free HTTP(S) URL in the default browser.
func OpenURL(rawURL string) error {
	address, err := browserURL(rawURL)
	if err != nil {
		return err
	}
	if err := windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(address), nil, nil, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("open URL in default browser: %w", err)
	}
	return nil
}

func browserURL(rawURL string) (string, error) {
	if !utf8.ValidString(rawURL) || strings.ContainsAny(rawURL, "\\\"") || strings.ContainsFunc(rawURL, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return "", errors.New("invalid browser URL")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return "", errors.New("browser URL must be an absolute HTTP(S) URL without credentials")
	}
	return parsed.String(), nil
}
