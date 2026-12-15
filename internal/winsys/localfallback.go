package winsys

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	qTokens := strings.Fields(qLow)
	asciiQuery := isPureASCIIQuery(query)
	compiledPinyin, hasPinyin := CompileHanziPinyinQuery(query)

	collectCap := max(maxResults*3, 80)
	if collectCap > 240 {
		collectCap = 240
	}

	// Level-by-level parallel BFS (up to 4 concurrent os.ReadDir workers) reduces
	// multi-subdirectory latency on high-RTT network/FUSE drives while keeping
	// deterministic shallow-first traversal.
	level := []string{scope}
	matched := make([]FileSearchItem, 0, min(collectCap, 64))
	totalMatched := 0
	visited := 0

	for depth := 0; depth < localFallbackMaxDepth && len(level) > 0 && visited < localFallbackMaxVisited; depth++ {
		if scanCtx.Err() != nil {
			break
		}
		type dirReadRes struct {
			dir     string
			entries []os.DirEntry
		}
		results := make([]dirReadRes, len(level))
		if len(level) == 1 {
			if ents, err := os.ReadDir(level[0]); err == nil {
				results[0] = dirReadRes{dir: level[0], entries: ents}
			}
		} else {
			workers := min(4, len(level))
			idxCh := make(chan int, len(level))
			for i := range level {
				idxCh <- i
			}
			close(idxCh)
			var wg sync.WaitGroup
			wg.Add(workers)
			for w := 0; w < workers; w++ {
				go func() {
					defer wg.Done()
					for idx := range idxCh {
						if scanCtx.Err() != nil {
							return
						}
						if ents, err := os.ReadDir(level[idx]); err == nil {
							results[idx] = dirReadRes{dir: level[idx], entries: ents}
						}
					}
				}()
			}
			wg.Wait()
		}

		var nextLevel []string
		for _, res := range results {
			if scanCtx.Err() != nil || visited >= localFallbackMaxVisited {
				break
			}
			for _, de := range res.entries {
				if scanCtx.Err() != nil || visited >= localFallbackMaxVisited {
					break
				}
				visited++

				name := de.Name()
				if name == "" || name == "." || name == ".." {
					continue
				}
				fullPath := filepath.Join(res.dir, name)
				isDir := de.IsDir()
				nameLow := fastToLowerASCII(name)

				if isDir {
					if kw, skip := localFallbackSkipDirs[nameLow]; skip && !strings.Contains(qLow, kw) {
						continue
					}
				}

				hit := query == ""
				if !hit {
					if strings.Contains(nameLow, qLow) {
						hit = true
					} else if len(qTokens) > 1 {
						allTok := true
						for _, tok := range qTokens {
							if strings.ContainsRune(tok, ':') || strings.HasPrefix(tok, "!") {
								continue
							}
							if !strings.Contains(nameLow, tok) {
								allTok = false
								break
							}
						}
						hit = allTok
					}
					if !hit && asciiQuery {
						stemLow := nameLow
						if dot := strings.LastIndexByte(nameLow, '.'); dot >= 0 {
							stemLow = nameLow[:dot]
						}
						if _, ok := scoreEnglishFuzzyPrepared(name, nameLow, stemLow, qTokens); ok {
							hit = true
						}
					}
					if !hit && hasPinyin && containsHanzi(name) {
						if idxItem, ok := PrepareIndexedHanziFile(FileSearchItem{Name: name, Dir: res.dir, Path: fullPath, IsDir: isDir}); ok {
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
							Dir:        res.dir,
							Path:       fullPath,
							IsDir:      isDir,
							Size:       size,
							ModifiedAt: modAt,
						})
					}
				}

				if isDir && depth+1 < localFallbackMaxDepth {
					if de.Type()&os.ModeSymlink == 0 {
						nextLevel = append(nextLevel, fullPath)
					}
				}
			}
		}
		level = nextLevel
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
