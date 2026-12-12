//go:build windows

package workbench

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func replaceFileAtomic(src, dst string) error {
	srcPtr, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(srcPtr, dstPtr, windows.MOVEFILE_WRITE_THROUGH|windows.MOVEFILE_REPLACE_EXISTING)
}

func browserDataBaseDir() string {
	return os.Getenv("LOCALAPPDATA")
}

func userInfinitySearchDirs() []string {
	seen := make(map[string]bool)
	var dirs []string
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		if expanded, err := registry.ExpandString(p); err == nil && strings.TrimSpace(expanded) != "" {
			p = expanded
		}
		p = os.Expand(p, func(name string) string { return os.Getenv(name) })
		p = filepath.Clean(p)
		k := strings.ToLower(p)
		if seen[k] {
			return
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			seen[k] = true
			dirs = append(dirs, p)
		}
	}
	if key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`, registry.QUERY_VALUE); err == nil {
		defer key.Close()
		for _, valName := range []string{"{374DE290-123F-4565-9164-39C4925E467B}", "Desktop", "Personal"} {
			if v, _, err := key.GetStringValue(valName); err == nil {
				add(v)
			}
		}
	}
	if home := os.Getenv("USERPROFILE"); home != "" {
		add(filepath.Join(home, "Downloads"))
		add(filepath.Join(home, "Desktop"))
		add(filepath.Join(home, "Documents"))
	}
	return dirs
}

func chromiumBrowserRoots(localAppData string) []chromiumBrowserRoot {
	localAppData = strings.TrimSpace(localAppData)
	if localAppData == "" {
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

	// 1. Well-known Chromium browsers (ordered by popularity/priority).
	addKnown("chrome", "Chrome", filepath.Join(localAppData, "Google", "Chrome", "User Data"), false)
	addKnown("edge", "Edge", filepath.Join(localAppData, "Microsoft", "Edge", "User Data"), false)
	if !addKnown("ego-lite", "Ego Lite", filepath.Join(localAppData, "Citro Labs", "ego lite", "User Data"), false) {
		addKnown("ego-lite", "Ego Lite", filepath.Join(localAppData, "ego lite", "User Data"), false)
	}
	addKnown("brave", "Brave", filepath.Join(localAppData, "BraveSoftware", "Brave-Browser", "User Data"), false)
	addKnown("vivaldi", "Vivaldi", filepath.Join(localAppData, "Vivaldi", "User Data"), false)
	if !addKnown("arc", "Arc", filepath.Join(localAppData, "Arc", "User Data"), false) {
		if matches, err := filepath.Glob(filepath.Join(localAppData, "Packages", "TheBrowserCompany.Arc_*", "LocalCache", "Local", "Arc", "User Data")); err == nil && len(matches) > 0 {
			addKnown("arc", "Arc", matches[0], false)
		}
	}
	addKnown("chromium", "Chromium", filepath.Join(localAppData, "Chromium", "User Data"), false)
	addKnown("cent", "Cent Browser", filepath.Join(localAppData, "CentBrowser", "User Data"), false)
	addKnown("yandex", "Yandex", filepath.Join(localAppData, "Yandex", "YandexBrowser", "User Data"), false)
	addKnown("thorium", "Thorium", filepath.Join(localAppData, "Thorium", "User Data"), false)
	if !addKnown("360chromex", "360 极速浏览器", filepath.Join(localAppData, "360ChromeX", "Chrome", "User Data"), false) {
		addKnown("360chromex", "360 极速浏览器", filepath.Join(localAppData, "360Chrome", "Chrome", "User Data"), false)
	}

	// Opera / Opera GX store profiles under %APPDATA%\Opera Software\...; only scan
	// APPDATA when it shares the same AppData parent as localAppData (keeps unit tests hermetic).
	if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" &&
		strings.EqualFold(filepath.Dir(filepath.Clean(localAppData)), filepath.Dir(filepath.Clean(appData))) {
		addKnown("opera", "Opera", filepath.Join(appData, "Opera Software", "Opera Stable"), true)
		addKnown("opera-gx", "Opera GX", filepath.Join(appData, "Opera Software", "Opera GX Stable"), true)
	}

	// 2. Auto-discover any other Chromium-based browsers under %LOCALAPPDATA% (1-2 levels deep).
	skipTop := map[string]bool{
		"temp": true, "packages": true, "programs": true, "microsoft": true,
		"envdock": true, "crashdumps": true, "d3dscache": true, "cache": true,
		"npm-cache": true, "pip": true, "jetbrains": true, "elevateddiagnostics": true,
		"squirreltemp": true, "publishers": true, "connecteddevicesplatform": true,
	}
	tryAutoDiscover := func(displayName, userData string) {
		clean := filepath.Clean(userData)
		key := strings.ToLower(clean)
		if seenPath[key] {
			return
		}
		lower := strings.ToLower(displayName)
		if strings.Contains(lower, "webview") || strings.Contains(lower, "edgewebview") {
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

	if topEntries, err := os.ReadDir(localAppData); err == nil {
		for _, top := range topEntries {
			if !top.IsDir() {
				continue
			}
			topName := top.Name()
			if strings.HasPrefix(topName, ".") || skipTop[strings.ToLower(topName)] {
				continue
			}
			topPath := filepath.Join(localAppData, topName)
			tryAutoDiscover(topName, filepath.Join(topPath, "User Data"))

			subEntries, err := os.ReadDir(topPath)
			if err != nil || len(subEntries) > 32 {
				continue
			}
			for _, sub := range subEntries {
				if !sub.IsDir() || strings.HasPrefix(sub.Name(), ".") || strings.EqualFold(sub.Name(), "User Data") {
					continue
				}
				tryAutoDiscover(sub.Name(), filepath.Join(topPath, sub.Name(), "User Data"))
			}
		}
	}

	return out
}
