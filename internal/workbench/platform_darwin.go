//go:build darwin

package workbench

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func replaceFileAtomic(src, dst string) error {
	return os.Rename(src, dst)
}

func browserDataBaseDir() string {
	// Allow unit tests to override browser root via LOCALAPPDATA.
	if override := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "Library", "Application Support")
}

func userInfinitySearchDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	var dirs []string
	for _, sub := range []string{"Downloads", "Desktop", "Documents"} {
		p := filepath.Join(home, sub)
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			dirs = append(dirs, p)
		}
	}
	return dirs
}

func chromiumBrowserRoots(appSupport string) []chromiumBrowserRoot {
	appSupport = strings.TrimSpace(appSupport)
	if appSupport == "" {
		return nil
	}

	out := make([]chromiumBrowserRoot, 0, 12)
	seenPath := make(map[string]bool, 16)
	seenID := make(map[string]bool, 16)

	addKnown := func(id, name, userData string, flat bool) bool {
		clean := filepath.Clean(userData)
		key := strings.ToLower(clean)
		if seenPath[key] || seenID[id] {
			return false
		}
		if info, err := os.Stat(clean); err != nil || !info.IsDir() {
			return false
		}
		if !hasChromiumProfileData(clean, flat) {
			return false
		}
		seenPath[key] = true
		seenID[id] = true
		out = append(out, chromiumBrowserRoot{
			ID:          id,
			Name:        name,
			UserData:    clean,
			FlatProfile: flat,
		})
		return true
	}

	// Well-known macOS Chromium browser locations under ~/Library/Application Support.
	addKnown("chrome", "Chrome", filepath.Join(appSupport, "Google", "Chrome"), false)
	addKnown("edge", "Edge", filepath.Join(appSupport, "Microsoft Edge"), false)
	if !addKnown("ego-lite", "Ego Lite", filepath.Join(appSupport, "Citro Labs", "ego lite"), false) {
		if !addKnown("ego-lite", "Ego Lite", filepath.Join(appSupport, "ego lite"), false) {
			addKnown("ego-lite", "Ego Lite", filepath.Join(appSupport, "Citro Labs", "ego lite", "User Data"), false)
		}
	}
	addKnown("brave", "Brave", filepath.Join(appSupport, "BraveSoftware", "Brave-Browser"), false)
	addKnown("arc", "Arc", filepath.Join(appSupport, "Arc", "User Data"), false)
	addKnown("vivaldi", "Vivaldi", filepath.Join(appSupport, "Vivaldi"), false)
	addKnown("chromium", "Chromium", filepath.Join(appSupport, "Chromium"), false)
	addKnown("opera", "Opera", filepath.Join(appSupport, "com.operasoftware.Opera"), true)
	addKnown("opera-gx", "Opera GX", filepath.Join(appSupport, "com.operasoftware.OperaGX"), true)
	addKnown("dia", "Dia", filepath.Join(appSupport, "Dia", "User Data"), false)
	addKnown("comet", "Comet", filepath.Join(appSupport, "Comet"), false)

	// Auto-discover any other Chromium browsers under ~/Library/Application Support.
	tryAutoDiscover := func(displayName, userData string) {
		clean := filepath.Clean(userData)
		key := strings.ToLower(clean)
		if seenPath[key] {
			return
		}
		if info, err := os.Stat(filepath.Join(clean, "Local State")); err != nil || info.IsDir() {
			return
		}
		if !hasChromiumProfileData(clean, false) {
			return
		}
		slug := sanitizeBrowserSlug(displayName)
		if slug == "" {
			return
		}
		id := slug
		for n := 2; seenID[id]; n++ {
			id = fmt.Sprintf("%s-%d", slug, n)
		}
		seenPath[key] = true
		seenID[id] = true
		out = append(out, chromiumBrowserRoot{
			ID:       id,
			Name:     displayName,
			UserData: clean,
		})
	}

	if entries, err := os.ReadDir(appSupport); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			name := entry.Name()
			if strings.EqualFold(name, "EnvDock") || strings.EqualFold(name, "Apple") {
				continue
			}
			p := filepath.Join(appSupport, name)
			tryAutoDiscover(name, p)
			tryAutoDiscover(name, filepath.Join(p, "User Data"))
		}
	}

	return out
}
