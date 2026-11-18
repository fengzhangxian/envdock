package winsys

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const elevationFlag = "--envdock-elevated-env-v1"

var shellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

type shellExecuteInfo struct {
	size       uint32
	mask       uint32
	window     windows.Handle
	verb       *uint16
	file       *uint16
	parameters *uint16
	directory  *uint16
	show       int32
	instance   windows.Handle
	idList     unsafe.Pointer
	class      *uint16
	classKey   windows.Handle
	hotKey     uint32
	icon       windows.Handle
	process    windows.Handle
}

func elevateEnvironment(change envChange) error {
	const (
		seeMaskNoCloseProcess = 0x00000040
		seeMaskNoAsync        = 0x00000100
	)
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find EnvDock executable: %w", err)
	}
	file, err := windows.UTF16FromString(exe)
	if err != nil {
		return fmt.Errorf("encode EnvDock executable path: %w", err)
	}
	args := strings.Join(change.elevationArgs(), " ")
	if len(file)+3+len(args) > 32767 {
		return errors.New("environment change exceeds the Windows elevated command-line limit")
	}
	info := shellExecuteInfo{
		mask:       seeMaskNoCloseProcess | seeMaskNoAsync,
		verb:       windows.StringToUTF16Ptr("runas"),
		file:       &file[0],
		parameters: windows.StringToUTF16Ptr(args),
		show:       windows.SW_HIDE,
	}
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, callErr := shellExecuteEx.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		return fmt.Errorf("start elevated EnvDock helper: %w", callErr)
	}
	if info.process == 0 {
		return errors.New("elevated EnvDock helper did not return a process handle")
	}
	defer windows.CloseHandle(info.process)
	// Windows owns the UAC prompt. Once it launches the helper, bound the
	// result wait; on timeout the caller must check the registry before retry.
	result, err := windows.WaitForSingleObject(info.process, 120_000)
	if err != nil {
		return fmt.Errorf("wait for elevated EnvDock helper: %w", err)
	}
	if result != windows.WAIT_OBJECT_0 {
		return errors.New("等待系统环境变量写入超时，请先刷新并确认实际值")
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.process, &code); err != nil {
		return fmt.Errorf("read elevated EnvDock helper result: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("%s system environment variable %q: %w", change.op, change.name, windows.Errno(code))
	}
	return nil
}

// The one-shot request is a fixed argument tuple, never a command or path.
// All nonconstant fields are base64url tokens; the value is not encrypted and
// is visible to processes that can inspect the elevated helper command line.
func (c envChange) elevationArgs() []string {
	args := []string{elevationFlag, c.op, base64.RawURLEncoding.EncodeToString([]byte(c.name))}
	if c.op == "set" {
		// Prefix the token so an empty value still occupies an argument.
		args = append(args, "v"+base64.RawURLEncoding.EncodeToString([]byte(c.value)))
	}
	return args
}

func decodeElevatedChange(args []string) (envChange, bool) {
	if len(args) < 3 || args[0] != elevationFlag {
		return envChange{}, false
	}
	change := envChange{op: args[1]}
	var value string
	switch change.op {
	case "set":
		if len(args) != 4 || !strings.HasPrefix(args[3], "v") {
			return envChange{}, false
		}
		value = args[3][1:]
	case "delete":
		if len(args) != 3 {
			return envChange{}, false
		}
	default:
		return envChange{}, false
	}
	decodedName, err := base64.RawURLEncoding.Strict().DecodeString(args[2])
	if err != nil {
		return envChange{}, false
	}
	decodedValue, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return envChange{}, false
	}
	change.name, change.value = string(decodedName), string(decodedValue)
	return change, change.validate() == nil
}

// HandleElevatedArgs handles the one-shot system environment helper mode. Pass
// os.Args[1:] before normal startup, and immediately exit with code if handled.
func HandleElevatedArgs(args []string) (handled bool, code int) {
	if len(args) == 0 || args[0] != elevationFlag {
		return false, 0
	}
	change, valid := decodeElevatedChange(args)
	if !valid {
		return true, int(windows.ERROR_INVALID_PARAMETER)
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return true, int(windows.ERROR_ELEVATION_REQUIRED)
	}
	if err := writeEnvironment(ScopeSystem, change); err != nil {
		var errno windows.Errno
		if errors.As(err, &errno) && errno != 0 {
			return true, int(errno)
		}
		return true, int(windows.ERROR_GEN_FAILURE)
	}
	return true, 0
}
