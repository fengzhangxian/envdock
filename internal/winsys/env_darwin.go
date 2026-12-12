//go:build darwin

package winsys

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// Variable represents a persistent environment variable on macOS.
type Variable struct {
	Scope      string
	Name       string
	Value      string
	Expandable bool
}

const (
	envDockBlockStart = "# >>> EnvDock environment >>>"
	envDockBlockEnd   = "# <<< EnvDock environment <<<"
)

// ValidateEnvName validates an environment variable identifier.
func ValidateEnvName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 256 {
		return errors.New("环境变量名称不能为空或过长")
	}
	for i, r := range name {
		if r == '_' || unicode.IsLetter(r) || (i > 0 && unicode.IsDigit(r)) {
			continue
		}
		return errors.New("环境变量名称只能包含字母、数字和下划线，且不能以数字开头")
	}
	return nil
}

func darwinProfilePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("无法定位用户主目录")
	}
	return filepath.Join(home, ".zshrc"), nil
}

func parseEnvDockShellBlock(content string) map[string]string {
	vars := make(map[string]string)
	startIdx := strings.Index(content, envDockBlockStart)
	if startIdx < 0 {
		return vars
	}
	endIdx := strings.Index(content[startIdx:], envDockBlockEnd)
	if endIdx < 0 {
		return vars
	}
	block := content[startIdx+len(envDockBlockStart) : startIdx+endIdx]
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "export ") {
			continue
		}
		kv := strings.TrimPrefix(line, "export ")
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		name := strings.TrimSpace(kv[:eq])
		val := strings.TrimSpace(kv[eq+1:])
		val = unquotePosixShellValue(val)
		if name != "" {
			vars[name] = val
		}
	}
	return vars
}

func quotePosixShellValue(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

func unquotePosixShellValue(v string) string {
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], `'\''`, "'")
	}
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return v[1 : len(v)-1]
	}
	return v
}

func writeEnvDockShellBlock(path string, vars map[string]string) error {
	existing, _ := os.ReadFile(path)
	content := string(existing)

	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var block strings.Builder
	if len(keys) > 0 {
		block.WriteString(envDockBlockStart + "\n")
		for _, k := range keys {
			block.WriteString("export ")
			block.WriteString(k)
			block.WriteByte('=')
			block.WriteString(quotePosixShellValue(vars[k]))
			block.WriteByte('\n')
		}
		block.WriteString(envDockBlockEnd + "\n")
	}

	var updated string
	startIdx := strings.Index(content, envDockBlockStart)
	if startIdx >= 0 {
		if relEnd := strings.Index(content[startIdx:], envDockBlockEnd); relEnd >= 0 {
			after := startIdx + relEnd + len(envDockBlockEnd)
			if after < len(content) && content[after] == '\n' {
				after++
			}
			updated = content[:startIdx] + block.String() + content[after:]
		} else {
			updated = content
		}
	} else if block.Len() > 0 {
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		updated = content + "\n" + block.String()
	} else {
		updated = content
	}

	tmp := path + ".envdock.tmp"
	if err := os.WriteFile(tmp, []byte(updated), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ListEnv returns persisted user variables (from ~/.zshrc EnvDock block + process env)
// or read-only system paths on macOS.
func ListEnv(scope, query string) ([]Variable, error) {
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" {
		scope = "user"
	}
	q := strings.ToLower(strings.TrimSpace(query))

	merged := make(map[string]string)
	if scope == "system" {
		if raw, err := os.ReadFile("/etc/paths"); err == nil {
			var parts []string
			for _, line := range strings.Split(string(raw), "\n") {
				if t := strings.TrimSpace(line); t != "" {
					parts = append(parts, t)
				}
			}
			if len(parts) > 0 {
				merged["PATH"] = strings.Join(parts, ":")
			}
		}
	} else if scope == "user" {
		for _, entry := range os.Environ() {
			if eq := strings.IndexByte(entry, '='); eq > 0 {
				merged[entry[:eq]] = entry[eq+1:]
			}
		}
		if path, err := darwinProfilePath(); err == nil {
			if raw, err := os.ReadFile(path); err == nil {
				for k, v := range parseEnvDockShellBlock(string(raw)) {
					merged[k] = v
				}
			}
		}
	} else {
		return nil, errors.New("环境变量范围仅支持 user 或 system")
	}

	out := make([]Variable, 0, len(merged))
	for k, v := range merged {
		if q != "" && !strings.Contains(strings.ToLower(k), q) && !strings.Contains(strings.ToLower(v), q) {
			continue
		}
		out = append(out, Variable{Scope: scope, Name: k, Value: v})
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// SetEnv persists a user environment variable in ~/.zshrc and applies it to launchctl + current process.
func SetEnv(scope, name, value string, _ bool) error {
	if strings.EqualFold(strings.TrimSpace(scope), "system") {
		return errors.New("macOS 系统级环境变量为只读，请修改当前用户变量")
	}
	if err := ValidateEnvName(name); err != nil {
		return err
	}
	if strings.ContainsRune(value, 0) || strings.ContainsAny(value, "\r\n") {
		return errors.New("环境变量值不能包含换行符或空字符")
	}
	path, err := darwinProfilePath()
	if err != nil {
		return err
	}
	existing, _ := os.ReadFile(path)
	vars := parseEnvDockShellBlock(string(existing))
	vars[name] = value
	if err := writeEnvDockShellBlock(path, vars); err != nil {
		return fmt.Errorf("写入 ~/.zshrc 失败：%w", err)
	}
	_ = os.Setenv(name, value)
	_ = exec.Command("/bin/launchctl", "setenv", name, value).Run()
	return nil
}

// DeleteEnv removes a user environment variable from the managed ~/.zshrc block and launchctl.
func DeleteEnv(scope, name string, _ bool) error {
	if strings.EqualFold(strings.TrimSpace(scope), "system") {
		return errors.New("macOS 系统级环境变量为只读")
	}
	if err := ValidateEnvName(name); err != nil {
		return err
	}
	path, err := darwinProfilePath()
	if err != nil {
		return err
	}
	existing, _ := os.ReadFile(path)
	vars := parseEnvDockShellBlock(string(existing))
	delete(vars, name)
	if err := writeEnvDockShellBlock(path, vars); err != nil {
		return fmt.Errorf("更新 ~/.zshrc 失败：%w", err)
	}
	_ = os.Unsetenv(name)
	_ = exec.Command("/bin/launchctl", "unsetenv", name).Run()
	return nil
}
