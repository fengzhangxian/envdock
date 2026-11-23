package middleware

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func isBatchScript(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".bat", ".cmd":
		return true
	default:
		return false
	}
}

func isOrdinaryDrivePath(path string) bool {
	volume := filepath.VolumeName(path)
	if !filepath.IsAbs(path) || len(volume) != 2 || volume[1] != ':' || strings.ContainsRune(path, 0) {
		return false
	}
	relative := path[3:]
	if relative != "" && !filepath.IsLocal(relative) {
		return false
	}
	// Treat DOS device aliases as reserved consistently across Windows releases.
	for _, name := range strings.FieldsFunc(relative, func(r rune) bool { return r == '\\' || r == '/' }) {
		base, _, _ := strings.Cut(name, ".")
		base = strings.ToUpper(strings.TrimRight(base, " "))
		switch base {
		case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
			return false
		}
		if len(base) > 3 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) {
			switch base[3:] {
			case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return false
			}
		}
	}
	return true
}

func isFixedDrivePath(path string) bool {
	if !isOrdinaryDrivePath(path) {
		return false // includes UNC, device paths, and alternate data streams
	}
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(path) + `\`)
	return err == nil && windows.GetDriveType(root) == windows.DRIVE_FIXED
}

func isSafeBatchText(s string) bool {
	return !strings.ContainsAny(s, `"%!^&|<>`) && strings.IndexFunc(s, unicode.IsControl) < 0
}

// Resolve again before launch, so a symlink or junction retargeted since
// registration cannot silently change a local script into a network launch.
func localLaunchPath(path string) (string, error) {
	if !isFixedDrivePath(path) {
		return "", errors.New("启动路径必须是本机固定磁盘上的绝对路径")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if !isFixedDrivePath(resolved) {
		return "", errors.New("启动路径必须位于本机固定磁盘")
	}
	return resolved, nil
}

func batchArguments(args []string) (string, error) {
	var out strings.Builder
	for n, arg := range args {
		if !isSafeBatchText(arg) || strings.ContainsAny(arg, "()") {
			return "", fmt.Errorf("第 %d 个批处理参数包含不支持的字符", n+1)
		}
		out.WriteByte(' ')
		if arg == "" || strings.ContainsAny(arg, " ,;=") {
			// Avoid ambiguity if the script forwards a quoted argument to a
			// native program, whose argv parser interprets backslash-quote.
			if strings.HasSuffix(arg, `\`) {
				return "", fmt.Errorf("第 %d 个批处理参数需要加引号，且不能以反斜杠结尾", n+1)
			}
			out.WriteByte('"')
			out.WriteString(arg)
			out.WriteByte('"')
		} else {
			out.WriteString(arg)
		}
	}
	return out.String(), nil
}

// CMD /S strips the outer pair after /C; the remaining script path is
// individually double-quoted. Never use CRT quoting for the /C payload.
func batchCommandLine(cmd, script string, args []string) (string, error) {
	if !isSafeBatchText(script) || !isBatchScript(script) {
		return "", errors.New("启动目标必须是安全的 .bat 或 .cmd 文件")
	}
	suffix, err := batchArguments(args)
	if err != nil {
		return "", err
	}
	line := `"` + cmd + `" /D /S /V:OFF /C ""` + script + `"` + suffix + `"`
	if len(utf16.Encode([]rune(line))) > 8191 {
		return "", errors.New("批处理命令行超过 cmd.exe 的 8191 字符限制")
	}
	return line, nil
}

func nativeLaunchPaths(i Instance) (target, workDir string, err error) {
	target, err = localLaunchPath(i.Executable)
	if err != nil {
		return "", "", fmt.Errorf("启动目标：%w", err)
	}
	workDir, err = localLaunchPath(i.WorkDir)
	if err != nil {
		return "", "", fmt.Errorf("工作目录：%w", err)
	}
	if isBatchScript(i.Executable) {
		if !isBatchScript(target) || !isSafeBatchText(target) || !isSafeBatchText(workDir) {
			return "", "", errors.New("批处理目标或工作目录无法解析为安全路径")
		}
	} else if !strings.EqualFold(filepath.Ext(target), ".exe") {
		return "", "", errors.New("启动目标无法解析为 .exe 文件")
	}
	return target, workDir, nil
}
