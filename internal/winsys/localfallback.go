package winsys

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	localFallbackMaxDepth   = 4
	localFallbackMaxVisited = 2500
	localFallbackBudget     = 1100 * time.Millisecond
)

var localFallbackSkipDirs = map[string]string{
	"$recycle.bin":              "recycle",
	"system volume information": "system volume information",
	"node_modules":              "node_modules",
	".git":                      ".git",
	"__pycache__":               "pycache",
}

// ScanLocalScopeFallback performs a bounded, cancellable breadth-first
// directory scan under scopeDir when the target directory (for example a
// mapped network drive, FUSE/rclone mount, or exFAT volume) is not present in
// Everything's index. It supports literal substring, Hanzi Pinyin, and English
// subsequence fuzzy matching, then ranks results with RankFileSearchItems.
func ScanLocalScopeFallback(ctx context.Context, scopeDir, rawQuery string, maxResults int, rules FileSearchRules) FileSearchResult {
	scope := normalizeRuleDir(scopeDir)
	if scope == "" {
		return FileSearchResult{Available: true, Items: []FileSearchItem{}}
	}
	if maxResults <= 0 {
		maxResults = 30
	}
	if maxResults > 100 {
		maxResults = 100
	}

	scanCtx, cancel := context.WithTimeout(ctx, localFallbackBudget)
	defer cancel()

	query := strings.TrimSpace(rawQuery)
	qLow := strings.ToLower(query)
	asciiQuery := isPureASCIIQuery(query)
	compiledPinyin, hasPinyin := CompileHanziPinyinQuery(query)

	collectCap := max(maxResults*3, 80)
	if collectCap > 240 {
		collectCap = 240
	}

	type queueEntry struct {
		dir   string
		depth int
	}
	queue := []queueEntry{{dir: scope, depth: 0}}
	matched := make([]FileSearchItem, 0, min(collectCap, 64))
	totalMatched := 0
	visited := 0

	for len(queue) > 0 && visited < localFallbackMaxVisited {
		if scanCtx.Err() != nil {
			break
		}
		cur := queue[0]
		queue = queue[1:]

		entries, err := os.ReadDir(cur.dir)
		if err != nil {
			continue
		}
		for _, de := range entries {
			if scanCtx.Err() != nil || visited >= localFallbackMaxVisited {
				break
			}
			visited++

			name := de.Name()
			if name == "" || name == "." || name == ".." {
				continue
			}
			fullPath := filepath.Join(cur.dir, name)
			isDir := de.IsDir()

			if isDir {
				if kw, skip := localFallbackSkipDirs[strings.ToLower(name)]; skip && !strings.Contains(qLow, kw) {
					continue
				}
			}

			hit := query == ""
			if !hit {
				if HasLiteralFileMatch(name, query) {
					hit = true
				} else if asciiQuery {
					if _, ok := ScoreEnglishFuzzy(name, query); ok {
						hit = true
					}
				}
				if !hit && hasPinyin && containsHanzi(name) {
					if idxItem, ok := PrepareIndexedHanziFile(FileSearchItem{Name: name, Dir: cur.dir, Path: fullPath, IsDir: isDir}); ok {
						hit = compiledPinyin.Match(&idxItem)
					}
				}
			}

			if hit {
				totalMatched++
				if len(matched) < collectCap {
					size := int64(-1)
					var modAt int64
					if info, infoErr := de.Info(); infoErr == nil {
						if !isDir {
							size = info.Size()
						}
						modAt = info.ModTime().Unix()
					}
					matched = append(matched, FileSearchItem{
						Name:       name,
						Dir:        cur.dir,
						Path:       fullPath,
						IsDir:      isDir,
						Size:       size,
						ModifiedAt: modAt,
					})
				}
			}

			if isDir && cur.depth+1 < localFallbackMaxDepth {
				// Avoid following reparse-point symlinks that could cycle on network/FUSE mounts.
				if de.Type()&os.ModeSymlink == 0 {
					queue = append(queue, queueEntry{dir: fullPath, depth: cur.depth + 1})
				}
			}
		}
	}

	if len(matched) > 1 {
		rankRules := rules
		rankRules.ScopeDir = scope
		matched = RankFileSearchItems(matched, query, rankRules)
	}
	if len(matched) > maxResults {
		matched = matched[:maxResults]
	}
	if len(matched) > totalMatched {
		totalMatched = len(matched)
	}
	return FileSearchResult{
		Available: true,
		Total:     totalMatched,
		Items:     matched,
	}
}
