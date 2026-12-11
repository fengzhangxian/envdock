package winsys

import (
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

// FileSearchRules controls Everything exclusion filtering and priority ranking.
type FileSearchRules struct {
	PriorityDirs []string
	ExcludeDirs  []string
	ExcludeNoise bool
}

type noiseRule struct {
	keyword string // if user query mentions this, skip excluding it
	pattern string // Everything negation clause
}

var defaultNoiseExclusions = []noiseRule{
	{keyword: "recycle", pattern: `!"\$Recycle.Bin\"`},
	{keyword: "winsxs", pattern: `!"\Windows\WinSxS\"`},
	{keyword: "prefetch", pattern: `!"\Windows\Prefetch\"`},
	{keyword: "temp", pattern: `!"\Windows\Temp\"`},
	{keyword: "temp", pattern: `!"\AppData\Local\Temp\"`},
	{keyword: "inetcache", pattern: `!"\AppData\Local\Microsoft\Windows\INetCache\"`},
	{keyword: "node_modules", pattern: `!"\node_modules\"`},
	{keyword: ".git", pattern: `!"\.git\objects\"`},
	{keyword: "pycache", pattern: `!"\__pycache__\"`},
}

var demotedArtifactExts = map[string]int{
	".tmp":    -18,
	".etl":    -18,
	".pf":     -18,
	".mui":    -18,
	".cat":    -16,
	".cab":    -16,
	".dmp":    -16,
	".bak":    -12,
	".old":    -12,
	".ini":    -10,
	".dat":    -10,
	".db-wal": -14,
	".db-shm": -14,
}

// BuildEverythingFilteredQuery expands Pinyin fuzzy search and appends
// Everything path-exclusion clauses from rules without breaking advanced syntax.
func BuildEverythingFilteredQuery(rawQuery string, rules FileSearchRules) string {
	trimmed := strings.TrimSpace(rawQuery)
	if trimmed == "" {
		return ""
	}
	expanded := ExpandEverythingPinyinQuery(trimmed)
	// Respect explicit path or advanced Everything syntax without injecting excludes.
	if strings.ContainsAny(trimmed, `\/|<>*"`) || strings.Contains(strings.ToLower(trimmed), "regex:") {
		return expanded
	}
	lowRaw := strings.ToLower(trimmed)

	var clauses []string
	clauses = append(clauses, expanded)

	if rules.ExcludeNoise {
		for _, nr := range defaultNoiseExclusions {
			if nr.keyword != "" && strings.Contains(lowRaw, nr.keyword) {
				continue
			}
			clauses = append(clauses, nr.pattern)
		}
	}

	seen := make(map[string]bool, len(rules.ExcludeDirs))
	for _, dir := range rules.ExcludeDirs {
		clean := normalizeRuleDir(dir)
		if clean == "" {
			continue
		}
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		seen[key] = true
		base := strings.ToLower(filepath.Base(clean))
		if base != "" && len(base) >= 2 && strings.Contains(lowRaw, base) {
			continue
		}
		if !strings.HasSuffix(clean, `\`) {
			clean += `\`
		}
		clauses = append(clauses, `!"`+clean+`"`)
	}

	return strings.Join(clauses, " ")
}

func normalizeRuleDir(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 512 || strings.ContainsAny(s, "\x00\r\n\"") {
		return ""
	}
	clean := filepath.Clean(s)
	if !filepath.IsAbs(clean) {
		return ""
	}
	return clean
}

// RankFileSearchItems applies priority-directory boosting, system/cache path
// demotion, filename match quality, and recency weighting to Everything results.
func RankFileSearchItems(items []FileSearchItem, rawQuery string, rules FileSearchRules) []FileSearchItem {
	if len(items) <= 1 {
		return items
	}
	qLow := strings.ToLower(strings.TrimSpace(rawQuery))
	qTokens := strings.Fields(qLow)
	asciiQuery := isPureASCIIQuery(qLow)
	now := time.Now().Unix()

	priorityPrefixes := make([]string, 0, len(rules.PriorityDirs))
	for _, d := range rules.PriorityDirs {
		if clean := normalizeRuleDir(d); clean != "" {
			p := strings.ToLower(clean)
			if !strings.HasSuffix(p, `\`) {
				p += `\`
			}
			priorityPrefixes = append(priorityPrefixes, p)
		}
	}

	type scored struct {
		item  FileSearchItem
		score int
		idx   int
	}
	list := make([]scored, len(items))
	for i, it := range items {
		sc := scoreFileItem(it, qLow, qTokens, asciiQuery, priorityPrefixes, now)
		list[i] = scored{item: it, score: sc, idx: i}
	}

	sort.SliceStable(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].idx < list[j].idx
	})

	out := make([]FileSearchItem, len(list))
	for i, s := range list {
		out[i] = s.item
	}
	return out
}

func scoreFileItem(it FileSearchItem, qLow string, qTokens []string, asciiQuery bool, priorityPrefixes []string, nowUnix int64) int {
	score := 0
	nameLow := strings.ToLower(it.Name)
	extLow := strings.ToLower(filepath.Ext(nameLow))
	stemLow := strings.TrimSuffix(nameLow, extLow)
	pathLow := strings.ToLower(it.Path)
	dirLow := strings.ToLower(it.Dir)

	// 1. Filename match quality.
	if qLow != "" {
		switch {
		case nameLow == qLow || stemLow == qLow:
			score += 48
		case strings.HasPrefix(nameLow, qLow):
			score += 34
		case strings.Contains(nameLow, qLow):
			score += 20
		default:
			matchedTokens := 0
			for _, tok := range qTokens {
				if tok != "" && strings.Contains(nameLow, tok) {
					matchedTokens++
				}
			}
			if matchedTokens > 0 {
				score += matchedTokens * 10
			} else if asciiQuery && containsHanzi(it.Name) {
				// Filename matched via Pinyin regex rather than incidental substring.
				score += 18
			}
		}
	}

	// 2. Priority directory boost (strongest for the priority folder itself and shallow files).
	for _, pref := range priorityPrefixes {
		if strings.EqualFold(pathLow+`\`, pref) {
			score += 40
			break
		}
		if strings.HasPrefix(pathLow, pref) {
			dirWithSlash := dirLow
			if !strings.HasSuffix(dirWithSlash, `\`) {
				dirWithSlash += `\`
			}
			if strings.EqualFold(dirWithSlash, pref) {
				score += 38
			} else {
				rel := strings.Trim(strings.TrimPrefix(dirWithSlash, pref), `\`)
				depth := strings.Count(rel, `\`) + 1
				if depth <= 2 {
					score += 28
				} else {
					score += 20
				}
			}
			break
		}
	}

	// 3. Gentle demotion for OS / cache locations unless explicitly searched.
	if strings.Contains(pathLow, `\windows\`) && !strings.Contains(qLow, "windows") {
		score -= 28
	} else if (strings.Contains(pathLow, `\appdata\`) || strings.Contains(pathLow, `\programdata\`)) && !strings.Contains(qLow, "appdata") && !strings.Contains(qLow, "programdata") {
		score -= 18
	}
	if (strings.Contains(pathLow, `\cache\`) || strings.Contains(pathLow, `\.cache\`)) && !strings.Contains(qLow, "cache") {
		score -= 14
	}

	// 4. Demote low-value system artifacts unless extension was explicitly requested.
	if !it.IsDir && extLow != "" {
		if pen, ok := demotedArtifactExts[extLow]; ok && !strings.Contains(qLow, strings.TrimPrefix(extLow, ".")) {
			score += pen
		}
	}

	// 5. Smooth recency bonus.
	if it.ModifiedAt > 0 && nowUnix >= it.ModifiedAt {
		age := nowUnix - it.ModifiedAt
		switch {
		case age <= 24*3600:
			score += 12
		case age <= 7*24*3600:
			score += 8
		case age <= 30*24*3600:
			score += 4
		}
	}

	if it.IsDir {
		score += 4
	}
	return score
}

func isPureASCIIQuery(s string) bool {
	if s == "" {
		return false
	}
	hasAlpha := false
	for _, r := range s {
		if r > 127 {
			return false
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasAlpha = true
		}
	}
	return hasAlpha
}

func containsHanzi(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
