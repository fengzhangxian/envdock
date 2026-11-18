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
		return "", errors.New("launch path must be absolute and on a local fixed drive")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if !isFixedDrivePath(resolved) {
		return "", errors.New("launch path must resolve to a local fixed drive")
	}
	return resolved, nil
}

func batchArguments(args []string) (string, error) {
	var out strings.Builder
	for n, arg := range args {
		if !isSafeBatchText(arg) || strings.ContainsAny(arg, "()") {
			return "", fmt.Errorf("batch argument %d contains a shell metacharacter or control character", n+1)
		}
		out.WriteByte(' ')
		if arg == "" || strings.ContainsAny(arg, " ,;=") {
			// Avoid ambiguity if the script forwards a quoted argument to a
			// native program, whose argv parser interprets backslash-quote.
			if strings.HasSuffix(arg, `\`) {
				return "", fmt.Errorf("batch argument %d requires quotes and cannot end in a backslash", n+1)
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
		return "", errors.New("the launch target must be a safe .bat or .cmd file")
	}
	suffix, err := batchArguments(args)
	if err != nil {
		return "", err
	}
	line := `"` + cmd + `" /D /S /V:OFF /C ""` + script + `"` + suffix + `"`
	if len(utf16.Encode([]rune(line))) > 8191 {
		return "", errors.New("batch command line exceeds the cmd.exe 8191-character limit")
	}
	return line, nil
}

func nativeLaunchPaths(i Instance) (target, workDir string, err error) {
	target, err = localLaunchPath(i.Executable)
	if err != nil {
		return "", "", fmt.Errorf("launch target: %w", err)
	}
	workDir, err = localLaunchPath(i.WorkDir)
	if err != nil {
		return "", "", fmt.Errorf("working directory: %w", err)
	}
	if isBatchScript(i.Executable) {
		if !isBatchScript(target) || !isSafeBatchText(target) || !isSafeBatchText(workDir) {
			return "", "", errors.New("batch target must resolve to a safe .bat or .cmd file and working directory")
		}
	} else if !strings.EqualFold(filepath.Ext(target), ".exe") {
		return "", "", errors.New("executable target must resolve to an .exe file")
	}
	return target, workDir, nil
}
