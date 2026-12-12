//go:build darwin

package winsys

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// InstalledApp describes a locally installed macOS .app bundle discoverable by quick search.
type InstalledApp struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // "desktop"
	Launch     string `json:"launch"`
	TargetPath string `json:"targetPath,omitempty"`
	SourcePath string `json:"sourcePath,omitempty"`
	Keywords   string `json:"keywords,omitempty"`
}

func appBundleRoots() []string {
	roots := []string{
		"/Applications",
		"/System/Applications",
		"/System/Applications/Utilities",
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		roots = append(roots, filepath.Join(home, "Applications"))
	}
	return roots
}

// DiscoverInstalledApps scans standard macOS application directories for .app bundles.
func DiscoverInstalledApps() ([]InstalledApp, error) {
	seen := make(map[string]bool, 128)
	out := make([]InstalledApp, 0, 128)

	var scan func(dir string, depth int)
	scan = func(dir string, depth int) {
		if depth > 2 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			full := filepath.Join(dir, name)
			if strings.HasSuffix(strings.ToLower(name), ".app") {
				clean := filepath.Clean(full)
				key := strings.ToLower(clean)
				if seen[key] {
					continue
				}
				seen[key] = true
				displayName, keywords := readMacAppMetadata(clean, strings.TrimSuffix(name, filepath.Ext(name)))
				sum := sha256.Sum256([]byte("macapp:" + key))
				out = append(out, InstalledApp{
					ID:         hex.EncodeToString(sum[:12]),
					Name:       displayName,
					Kind:       "desktop",
					Launch:     clean,
					TargetPath: clean,
					SourcePath: clean,
					Keywords:   keywords,
				})
				continue
			}
			if depth < 2 {
				scan(full, depth+1)
			}
		}
	}

	for _, root := range appBundleRoots() {
		scan(root, 0)
	}

	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func readMacAppMetadata(appBundle, fallback string) (string, string) {
	plistPath := filepath.Join(appBundle, "Contents", "Info.plist")
	out, err := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", plistPath).Output()
	if err != nil || len(out) == 0 {
		return fallback, fallback
	}
	var info map[string]any
	if json.Unmarshal(out, &info) != nil {
		return fallback, fallback
	}
	display := ""
	for _, k := range []string{"CFBundleDisplayName", "CFBundleName"} {
		if v, ok := info[k].(string); ok && strings.TrimSpace(v) != "" {
			display = strings.TrimSpace(v)
			break
		}
	}
	if display == "" {
		display = fallback
	}
	var kw []string
	if fallback != "" && !strings.EqualFold(fallback, display) {
		kw = append(kw, fallback)
	}
	if bid, ok := info["CFBundleIdentifier"].(string); ok && strings.TrimSpace(bid) != "" {
		kw = append(kw, strings.TrimSpace(bid))
	}
	return display, strings.Join(kw, " ")
}

func resolveMacAppIconFile(appBundle string) string {
	resDir := filepath.Join(appBundle, "Contents", "Resources")
	plistPath := filepath.Join(appBundle, "Contents", "Info.plist")
	if out, err := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", plistPath).Output(); err == nil {
		var info map[string]any
		if json.Unmarshal(out, &info) == nil {
			for _, k := range []string{"CFBundleIconFile", "CFBundleIconName"} {
				if v, ok := info[k].(string); ok && strings.TrimSpace(v) != "" {
					iconName := strings.TrimSpace(v)
					if !strings.HasSuffix(strings.ToLower(iconName), ".icns") {
						iconName += ".icns"
					}
					candidate := filepath.Join(resDir, iconName)
					if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
						return candidate
					}
				}
			}
		}
	}
	if entries, err := os.ReadDir(resDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".icns") {
				return filepath.Join(resDir, e.Name())
			}
		}
	}
	return ""
}

// ExtractShellIconsPNG converts macOS .app bundle .icns icons to raw PNG bytes via sips.
func ExtractShellIconsPNG(targets map[string]string, size int) map[string][]byte {
	out := make(map[string][]byte, len(targets))
	if len(targets) == 0 {
		return out
	}
	if size <= 0 {
		size = 48
	}
	sips, err := exec.LookPath("sips")
	if err != nil {
		sips = "/usr/bin/sips"
		if _, statErr := os.Stat(sips); statErr != nil {
			return out
		}
	}

	tmpDir, err := os.MkdirTemp("", "envdock-mac-icons-*")
	if err != nil {
		return out
	}
	defer os.RemoveAll(tmpDir)

	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, 4)
	)
	sizeArg := strconv.Itoa(size)

	idx := 0
	for id, target := range targets {
		clean := filepath.Clean(strings.TrimSpace(target))
		if clean == "" {
			continue
		}
		var iconSrc string
		low := strings.ToLower(clean)
		if strings.HasSuffix(low, ".app") {
			iconSrc = resolveMacAppIconFile(clean)
		} else if strings.HasSuffix(low, ".icns") {
			iconSrc = clean
		}
		if iconSrc == "" {
			continue
		}
		idx++
		wg.Add(1)
		go func(i int, key, src string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			pngPath := filepath.Join(tmpDir, strconv.Itoa(i)+".png")
			cmd := exec.Command(sips, "-s", "format", "png", "-z", sizeArg, sizeArg, src, "--out", pngPath)
			if cmd.Run() != nil {
				return
			}
			raw, readErr := os.ReadFile(pngPath)
			if readErr != nil || len(raw) == 0 || len(raw) > 512<<10 {
				return
			}
			mu.Lock()
			out[key] = raw
			mu.Unlock()
		}(idx, id, iconSrc)
	}
	wg.Wait()
	return out
}
