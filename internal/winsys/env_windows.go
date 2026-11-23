package winsys

import (
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	ScopeUser   = "user"
	ScopeSystem = "system"

	userEnvKey   = `Environment`
	systemEnvKey = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
)

var (
	// ErrElevationRequired means no system environment change was attempted.
	ErrElevationRequired = errors.New("system environment changes require explicit elevation authorization")
	// ErrEnvironmentNotification means the write succeeded, but its broadcast failed.
	ErrEnvironmentNotification = errors.New("environment changed, but the Windows notification failed")
)

// Variable is a persistent registry value. Value is not expanded.
type Variable struct {
	Scope      string
	Name       string
	Value      string
	Expandable bool
}

func environmentKey(scope string) (registry.Key, string, error) {
	switch scope {
	case ScopeUser:
		return registry.CURRENT_USER, userEnvKey, nil
	case ScopeSystem:
		return registry.LOCAL_MACHINE, systemEnvKey, nil
	default:
		return 0, "", fmt.Errorf("invalid environment scope %q", scope)
	}
}

// ListEnv returns persistent variables in one scope, optionally matching the
// query as a case-insensitive substring of the name or unexpanded value.
func ListEnv(scope, query string) ([]Variable, error) {
	root, path, err := environmentKey(scope)
	if err != nil {
		return nil, err
	}
	result := make([]Variable, 0)
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s environment: %w", scope, err)
	}
	defer key.Close()
	names, err := key.ReadValueNames(-1)
	if err != nil {
		return nil, fmt.Errorf("enumerate %s environment: %w", scope, err)
	}
	query = strings.ToLower(query)
	for _, name := range names {
		if name == "" {
			continue
		}
		value, typ, err := key.GetStringValue(name)
		if errors.Is(err, registry.ErrNotExist) || errors.Is(err, registry.ErrUnexpectedType) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s environment variable %q: %w", scope, name, err)
		}
		if strings.Contains(strings.ToLower(name), query) || strings.Contains(strings.ToLower(value), query) {
			result = append(result, Variable{Scope: scope, Name: name, Value: value, Expandable: typ == registry.EXPAND_SZ})
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return strings.ToLower(result[i].Name) < strings.ToLower(result[j].Name)
	})
	return result, nil
}

// SetEnv adds or updates a persistent environment variable. A system write
// requires elevate=true, even when the caller is already running elevated.
func SetEnv(scope, name, value string, elevate bool) error {
	return changeEnvironment(scope, envChange{op: "set", name: name, value: value}, elevate)
}

// DeleteEnv removes a persistent variable if present. System writes require
// elevate=true, even when the caller is already running elevated.
func DeleteEnv(scope, name string, elevate bool) error {
	return changeEnvironment(scope, envChange{op: "delete", name: name}, elevate)
}

type envChange struct {
	op, name, value string
}

func (c envChange) validate() error {
	if !utf8.ValidString(c.name) || strings.TrimSpace(c.name) == "" || strings.ContainsRune(c.name, '=') || strings.ContainsFunc(c.name, unicode.IsControl) {
		return errors.New("invalid environment variable name")
	}
	switch c.op {
	case "set":
		if !utf8.ValidString(c.value) || strings.ContainsRune(c.value, 0) {
			return errors.New("invalid environment variable value")
		}
	case "delete":
		if c.value != "" {
			return errors.New("delete does not accept an environment variable value")
		}
	default:
		return errors.New("invalid environment operation")
	}
	return nil
}

// ValidateEnvName checks a variable name before a batch touches the registry.
func ValidateEnvName(name string) error {
	return envChange{op: "delete", name: name}.validate()
}

func changeEnvironment(scope string, change envChange, elevate bool) error {
	if _, _, err := environmentKey(scope); err != nil {
		return err
	}
	if err := change.validate(); err != nil {
		return err
	}
	if scope == ScopeSystem && !elevate {
		return ErrElevationRequired
	}
	if scope == ScopeSystem && !windows.GetCurrentProcessToken().IsElevated() {
		if err := elevateEnvironment(change); err != nil {
			return err
		}
	} else if err := writeEnvironment(scope, change); err != nil {
		return err
	}
	if err := broadcastEnvironmentChange(); err != nil {
		return fmt.Errorf("环境变量已写入，但通知系统刷新失败：%w", err)
	}
	return nil
}

func writeEnvironment(scope string, change envChange) error {
	root, path, err := environmentKey(scope)
	if err != nil {
		return err
	}
	var key registry.Key
	if scope == ScopeUser && change.op == "set" {
		key, _, err = registry.CreateKey(root, path, registry.QUERY_VALUE|registry.SET_VALUE)
	} else {
		key, err = registry.OpenKey(root, path, registry.QUERY_VALUE|registry.SET_VALUE)
	}
	if errors.Is(err, registry.ErrNotExist) && change.op == "delete" {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s environment for writing: %w", scope, err)
	}
	defer key.Close()

	if change.op == "delete" {
		err = key.DeleteValue(change.name)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
	} else {
		_, typ, readErr := key.GetValue(change.name, nil)
		if readErr != nil && !errors.Is(readErr, registry.ErrNotExist) {
			return fmt.Errorf("read registry type for %s environment variable %q: %w", scope, change.name, readErr)
		}
		if typ == registry.EXPAND_SZ || hasEnvironmentReference(change.value) {
			err = key.SetExpandStringValue(change.name, change.value)
		} else {
			err = key.SetStringValue(change.name, change.value)
		}
	}
	if err != nil {
		return fmt.Errorf("%s %s environment variable %q: %w", change.op, scope, change.name, err)
	}
	return nil
}

func hasEnvironmentReference(value string) bool {
	previous := -1
	for i := 0; i < len(value); i++ {
		if value[i] == '%' {
			if previous >= 0 && i-previous > 1 {
				return true
			}
			previous = i
		}
	}
	return false
}

var sendMessageTimeout = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

func broadcastEnvironmentChange() error {
	const (
		hwndBroadcast   = 0xffff
		wmSettingChange = 0x001a
		smtoAbortIfHung = 0x0002
	)
	environment := windows.StringToUTF16Ptr("Environment")
	var result uintptr
	ok, _, err := sendMessageTimeout.Call(hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(environment)), smtoAbortIfHung, 200, uintptr(unsafe.Pointer(&result)))
	runtime.KeepAlive(environment)
	if ok == 0 {
		if err == windows.ERROR_SUCCESS {
			return ErrEnvironmentNotification
		}
		return fmt.Errorf("%w: %w", ErrEnvironmentNotification, err)
	}
	return nil
}
