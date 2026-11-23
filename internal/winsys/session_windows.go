package winsys

import (
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runKey        = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValueName  = "EnvDock"
	autostartTask = "EnvDock"
)

// autostartArgs is fixed before the first Settings query. A custom data root
// must be part of the task action, otherwise sign-in starts another database.
var autostartArgs []string

// SetAutostartArguments configures the arguments written into the logon task
// and required when reading it back. Call once with the resolved data root.
func SetAutostartArguments(args []string) {
	autostartArgs = append([]string(nil), args...)
}

func autostartArguments() (string, error) {
	if len(autostartArgs) == 0 {
		return "", nil
	}
	quoted := make([]string, len(autostartArgs))
	for i, arg := range autostartArgs {
		if strings.ContainsAny(arg, "\x00\r\n") {
			return "", errors.New("autostart argument contains an invalid character")
		}
		quoted[i] = quoteWindowsArgument(arg)
	}
	return strings.Join(quoted, " "), nil
}

// Autostart reports whether the per-user logon task exists and starts this
// executable with highest privileges. A legacy Run entry is reported too so
// MigrateAutostart can convert it on the next elevated start.
func Autostart() (bool, error) {
	exe, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("find EnvDock executable: %w", err)
	}
	definition, found, err := queryAutostartTask()
	if err != nil {
		return false, err
	}
	if found {
		return definition.runsExecutable(exe), nil
	}
	command, ok, err := legacyRunValue()
	if err != nil || !ok {
		return false, err
	}
	return autostartMatches(command, exe), nil
}

func autostartMatches(command, exe string) bool {
	args, err := windows.DecomposeCommandLine(strings.TrimSpace(command))
	return err == nil && len(args) == 1 && filepath.IsAbs(args[0]) && strings.EqualFold(filepath.Clean(args[0]), filepath.Clean(exe))
}

// SetAutostart creates or removes the per-user logon task. The task starts
// EnvDock elevated at sign-in without a UAC prompt, which a Run entry cannot do.
func SetAutostart(enable bool) error {
	if enable {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("find EnvDock executable: %w", err)
		}
		if err := createAutostartTask(exe); err != nil {
			return err
		}
	} else if err := deleteAutostartTask(); err != nil {
		return err
	}
	return deleteLegacyRun()
}

// MigrateAutostart converts a legacy Run entry that starts this executable into
// the highest-privilege logon task, so sign-in does not raise a UAC prompt.
func MigrateAutostart() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find EnvDock executable: %w", err)
	}
	command, ok, err := legacyRunValue()
	if err != nil || !ok || !autostartMatches(command, exe) {
		return err
	}
	if err := createAutostartTask(exe); err != nil {
		return err
	}
	return deleteLegacyRun()
}

func legacyRunValue() (string, bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("open current-user autostart key: %w", err)
	}
	defer key.Close()
	command, _, err := key.GetStringValue(runValueName)
	if errors.Is(err, registry.ErrNotExist) || errors.Is(err, registry.ErrUnexpectedType) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read EnvDock autostart: %w", err)
	}
	return command, true, nil
}

func deleteLegacyRun() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open current-user autostart key for writing: %w", err)
	}
	defer key.Close()
	if err := key.DeleteValue(runValueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return fmt.Errorf("remove legacy EnvDock autostart: %w", err)
	}
	return nil
}

type autostartDefinition struct {
	Principals []struct {
		RunLevel string `xml:"RunLevel"`
	} `xml:"Principals>Principal"`
	Actions []struct {
		Command   string `xml:"Command"`
		Arguments string `xml:"Arguments"`
	} `xml:"Actions>Exec"`
}

func (d autostartDefinition) runsExecutable(exe string) bool {
	expectedArgs, err := autostartArguments()
	if err != nil || len(d.Actions) != 1 || strings.TrimSpace(d.Actions[0].Arguments) != expectedArgs {
		return false
	}
	command := strings.TrimSpace(d.Actions[0].Command)
	if !filepath.IsAbs(command) || !strings.EqualFold(filepath.Clean(command), filepath.Clean(exe)) {
		return false
	}
	for _, principal := range d.Principals {
		if strings.EqualFold(strings.TrimSpace(principal.RunLevel), "HighestAvailable") {
			return true
		}
	}
	return false
}

// autostartTaskXML builds a schema-ordered task definition. The task runs as
// the interactive user with highest available privileges, so it needs no UAC
// prompt and no stored password.
func autostartTaskXML(exe, sid string) (string, error) {
	if !filepath.IsAbs(exe) || strings.ContainsAny(exe, "\x00\r\n") {
		return "", errors.New("invalid EnvDock executable path")
	}
	args, err := autostartArguments()
	if err != nil {
		return "", err
	}
	var command, arguments, user strings.Builder
	if err := xml.EscapeText(&command, []byte(exe)); err != nil {
		return "", fmt.Errorf("encode EnvDock executable path: %w", err)
	}
	if err := xml.EscapeText(&arguments, []byte(args)); err != nil {
		return "", fmt.Errorf("encode EnvDock autostart arguments: %w", err)
	}
	if err := xml.EscapeText(&user, []byte(sid)); err != nil {
		return "", fmt.Errorf("encode current user SID: %w", err)
	}
	exec := `<Command>` + command.String() + `</Command>`
	if arguments.Len() > 0 {
		exec += `<Arguments>` + arguments.String() + `</Arguments>`
	}
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>EnvDock</Description></RegistrationInfo>
  <Triggers><LogonTrigger><Enabled>true</Enabled><UserId>` + user.String() + `</UserId></LogonTrigger></Triggers>
  <Principals><Principal id="Author"><UserId>` + user.String() + `</UserId><LogonType>InteractiveToken</LogonType><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
  </Settings>
  <Actions Context="Author"><Exec>` + exec + `</Exec></Actions>
</Task>
`, nil
}

func currentUserSID() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("read current user: %w", err)
	}
	return user.User.Sid.String(), nil
}

func queryAutostartTask() (autostartDefinition, bool, error) {
	return queryScheduledTask(autostartTask)
}

func queryScheduledTask(name string) (autostartDefinition, bool, error) {
	out, err := runSchtasks("/Query", "/TN", name, "/XML")
	if err != nil {
		// schtasks exits with code 1 for a missing task, which is the normal
		// disabled state. Enabling autostart recreates the task if needed.
		return autostartDefinition{}, false, nil
	}
	var definition autostartDefinition
	if err := parseAutostartTask(decodeTaskOutput(out), &definition); err != nil {
		return autostartDefinition{}, false, fmt.Errorf("parse EnvDock autostart task: %w", err)
	}
	return definition, true, nil
}

// parseAutostartTask decodes a task definition that may declare UTF-16 while
// the bytes were already decoded to a Go string.
func parseAutostartTask(text string, definition *autostartDefinition) error {
	decoder := xml.NewDecoder(strings.NewReader(text))
	decoder.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	return decoder.Decode(definition)
}

func createAutostartTask(exe string) error {
	return createScheduledTask(autostartTask, exe)
}

func createScheduledTask(name, exe string) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	text, err := autostartTaskXML(exe, sid)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp("", "envdock-autostart-*.xml")
	if err != nil {
		return fmt.Errorf("create autostart task file: %w", err)
	}
	path := file.Name()
	file.Close()
	defer os.Remove(path)
	if err := writeUTF16LE(path, text); err != nil {
		return err
	}
	if _, err := runSchtasks("/Create", "/TN", name, "/XML", path, "/F"); err != nil {
		return fmt.Errorf("创建登录启动任务失败（schtasks 退出码 %d）", schtasksExitCode(err))
	}
	return nil
}

func deleteAutostartTask() error {
	return deleteScheduledTask(autostartTask)
}

func deleteScheduledTask(name string) error {
	if _, err := runSchtasks("/Delete", "/TN", name, "/F"); err != nil {
		if schtasksExitCode(err) == 1 {
			return nil // already absent
		}
		return fmt.Errorf("删除登录启动任务失败（schtasks 退出码 %d）", schtasksExitCode(err))
	}
	return nil
}

func runSchtasks(args ...string) ([]byte, error) {
	// 计划任务服务异常时 schtasks 可能长时间不返回；设置上限，避免
	// 设置查询或退出收尾被无限期阻塞。
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "schtasks.exe", args...)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := command.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, errors.New("schtasks 调用超时")
	}
	return out, err
}

func schtasksExitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// writeUTF16LE writes a BOM-prefixed UTF-16LE file, which schtasks expects for
// task definitions that contain non-ASCII text.
func writeUTF16LE(path, text string) error {
	units, err := windows.UTF16FromString(text)
	if err != nil {
		return fmt.Errorf("encode autostart task: %w", err)
	}
	units = units[:len(units)-1] // drop the terminating NUL
	buf := make([]byte, 2+len(units)*2)
	buf[0], buf[1] = 0xFF, 0xFE
	for i, unit := range units {
		binary.LittleEndian.PutUint16(buf[2+i*2:], unit)
	}
	if err := os.WriteFile(path, buf, 0600); err != nil {
		return fmt.Errorf("write autostart task: %w", err)
	}
	return nil
}

func decodeTaskOutput(out []byte) string {
	if len(out) >= 2 && out[0] == 0xFF && out[1] == 0xFE {
		return decodeUTF16LE(out[2:])
	}
	if len(out) >= 3 && out[0] == 0xEF && out[1] == 0xBB && out[2] == 0xBF {
		return string(out[3:])
	}
	// Some schtasks versions omit the BOM but still emit UTF-16LE.
	if len(out) >= 4 && out[1] == 0 && out[3] == 0 {
		return decodeUTF16LE(out)
	}
	return string(out)
}

func decodeUTF16LE(raw []byte) string {
	units := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		units = append(units, binary.LittleEndian.Uint16(raw[i:]))
	}
	return windows.UTF16ToString(units)
}

// OpenURL opens an absolute, credential-free HTTP(S) URL in the default browser.
func OpenURL(rawURL string) error {
	address, err := browserURL(rawURL)
	if err != nil {
		return err
	}
	if IsElevated() {
		// explorer.exe runs as the interactive user, so the browser is not
		// started with this elevated token. Resolve it from the Windows
		// directory explicitly; a bare name would let the current directory or
		// PATH pick an attacker-controlled executable at high integrity.
		winDir, dirErr := windows.GetWindowsDirectory()
		if dirErr != nil {
			return fmt.Errorf("定位 Windows 目录失败：%w", dirErr)
		}
		explorer := filepath.Join(winDir, "explorer.exe")
		if _, statErr := os.Stat(explorer); statErr != nil {
			return fmt.Errorf("找不到资源管理器：%w", statErr)
		}
		if err := windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(explorer), windows.StringToUTF16Ptr(address), nil, windows.SW_SHOWNORMAL); err != nil {
			return fmt.Errorf("open URL through the desktop shell: %w", err)
		}
		return nil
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
