package winsys

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// FileUsageStat carries click frequency, recency, and learned query affinity
// for a single local file/folder path.
type FileUsageStat struct {
	Count    int
	LastUsed int64
	Queries  map[string]int
	RawPath  string
}

// FileSearchRules controls Everything exclusion filtering and priority ranking.
type FileSearchRules struct {
	ScopeDir     string
	PriorityDirs []string
	ExcludeDirs  []string
	ExcludeNoise bool
	Usage        map[string]FileUsageStat // lowercase clean path -> stat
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

var defaultNoisePathParts = []struct {
	keyword string
	substr  string
}{
	{keyword: "recycle", substr: `\$recycle.bin\`},
	{keyword: "winsxs", substr: `\windows\winsxs\`},
	{keyword: "prefetch", substr: `\windows\prefetch\`},
	{keyword: "temp", substr: `\windows\temp\`},
	{keyword: "temp", substr: `\appdata\local\temp\`},
	{keyword: "inetcache", substr: `\appdata\local\microsoft\windows\inetcache\`},
	{keyword: "node_modules", substr: `\node_modules\`},
	{keyword: ".git", substr: `\.git\objects\`},
	{keyword: "pycache", substr: `\__pycache__\`},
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
	scope := normalizeRuleDir(rules.ScopeDir)
	if scope != "" {
		if !strings.HasSuffix(scope, `\`) {
			scope += `\`
		}
		if trimmed == "" {
			return `path:"` + scope + `"`
		}
		return `path:"` + scope + `" <` + ExpandEverythingPinyinQuery(trimmed) + `>`
	}
	if trimmed == "" {
		return ""
	}
	expanded := ExpandEverythingPinyinQuery(trimmed)
	// Respect explicit path or advanced Everything syntax without injecting excludes.
	if strings.ContainsAny(trimmed, `\/|<>*"`) || strings.Contains(strings.ToLower(trimmed), "regex:") {
		return expanded
	}
	return appendEverythingExclusions(expanded, trimmed, rules)
}

// isAdvancedEverythingQuery reports whether rawQuery already uses native
// Everything operators or path qualifiers that must be sent untouched.
func isAdvancedEverythingQuery(trimmed string) bool {
	return strings.ContainsAny(trimmed, `\/|<>*"`) || strings.Contains(strings.ToLower(trimmed), "regex:")
}

// BuildEverythingLiteralQuery builds a fast literal Everything query (without
// Pinyin regex expansion) while honoring ScopeDir and exclusion rules.
func BuildEverythingLiteralQuery(rawQuery string, rules FileSearchRules) string {
	trimmed := strings.TrimSpace(rawQuery)
	scope := normalizeRuleDir(rules.ScopeDir)
	if scope != "" {
		if !strings.HasSuffix(scope, `\`) {
			scope += `\`
		}
		if trimmed == "" {
			return `path:"` + scope + `"`
		}
		return `path:"` + scope + `" ` + trimmed
	}
	if trimmed == "" {
		return ""
	}
	if isAdvancedEverythingQuery(trimmed) {
		return trimmed
	}
	return appendEverythingExclusions(trimmed, trimmed, rules)
}

// BuildEverythingAnchorQuery constructs an O(log N) Everything filename-index
// lookup ("wfn:<name>" for dotted filenames, "startwith:<name>" for plain single
// tokens) so older exact/prefix matches are never truncated out of DateModDesc
// or NameAsc top windows.
func BuildEverythingAnchorQuery(rawQuery string, rules FileSearchRules) (string, bool) {
	trimmed := strings.TrimSpace(rawQuery)
	if trimmed == "" || len(trimmed) < 2 || len(trimmed) > 120 {
		return "", false
	}
	if isAdvancedEverythingQuery(trimmed) || strings.ContainsAny(trimmed, " \t:!") {
		return "", false
	}
	scope := normalizeRuleDir(rules.ScopeDir)
	prefix := "startwith:" + trimmed
	if hasLikelyFileExtension(trimmed) {
		prefix = "wfn:" + trimmed
	}
	if scope != "" {
		if !strings.HasSuffix(scope, `\`) {
			scope += `\`
		}
		return `path:"` + scope + `" ` + prefix, true
	}
	return appendEverythingExclusions(prefix, trimmed, rules), true
}

func hasLikelyFileExtension(tok string) bool {
	dot := strings.LastIndexByte(tok, '.')
	if dot <= 0 || dot >= len(tok)-1 {
		return false
	}
	ext := tok[dot+1:]
	if len(ext) < 1 || len(ext) > 8 {
		return false
	}
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

type compiledFileSearchRules struct {
	scopePrefix     string
	noiseSubstrs    []string
	excludePrefixes []string
}

func compileFileSearchRules(rawQuery string, rules FileSearchRules) compiledFileSearchRules {
	lowRaw := strings.ToLower(strings.TrimSpace(rawQuery))
	if scope := normalizeRuleDir(rules.ScopeDir); scope != "" {
		sp := strings.ToLower(scope)
		if !strings.HasSuffix(sp, `\`) {
			sp += `\`
		}
		return compiledFileSearchRules{scopePrefix: sp}
	}
	var c compiledFileSearchRules
	if rules.ExcludeNoise {
		c.noiseSubstrs = make([]string, 0, len(defaultNoisePathParts))
		for _, nr := range defaultNoisePathParts {
			if nr.keyword != "" && strings.Contains(lowRaw, nr.keyword) {
				continue
			}
			c.noiseSubstrs = append(c.noiseSubstrs, nr.substr)
		}
	}
	if len(rules.ExcludeDirs) > 0 {
		c.excludePrefixes = make([]string, 0, len(rules.ExcludeDirs))
		for _, dir := range rules.ExcludeDirs {
			clean := normalizeRuleDir(dir)
			if clean == "" {
				continue
			}
			base := strings.ToLower(filepath.Base(clean))
			if base != "" && len(base) >= 2 && strings.Contains(lowRaw, base) {
				continue
			}
			pref := strings.ToLower(clean)
			if !strings.HasSuffix(pref, `\`) {
				pref += `\`
			}
			c.excludePrefixes = append(c.excludePrefixes, pref)
		}
	}
	return c
}

func (c *compiledFileSearchRules) match(pathLower string) bool {
	if c.scopePrefix != "" {
		return strings.HasPrefix(pathLower, c.scopePrefix)
	}
	for _, sub := range c.noiseSubstrs {
		if strings.Contains(pathLower, sub) {
			return false
		}
	}
	for _, pref := range c.excludePrefixes {
		if strings.HasPrefix(pathLower, pref) {
			return false
		}
	}
	return true
}

// MatchesFileSearchRules checks whether a path passes ScopeDir, default noise
// exclusions, and custom ExcludeDirs in memory (mirroring Everything clauses).
func MatchesFileSearchRules(pathLower, rawQuery string, rules FileSearchRules) bool {
	c := compileFileSearchRules(rawQuery, rules)
	return c.match(pathLower)
}

func canNarrowFromParent(parentLow, childLow string, rules FileSearchRules) bool {
	if parentLow == "" || childLow == "" || len(childLow) < len(parentLow) {
		return false
	}
	// Never narrow when child introduces Everything modifiers or negation.
	if strings.ContainsAny(childLow, ":!") || isAdvancedEverythingQuery(childLow) {
		return false
	}
	// Every token in parent must be contained in child as a contiguous substring
	// so every file matching child is guaranteed to have matched parent.
	pFields := strings.Fields(parentLow)
	if len(pFields) == 0 {
		return false
	}
	for _, pf := range pFields {
		if !strings.Contains(childLow, pf) {
			return false
		}
	}
	// If child newly exempts a default-noise keyword or excluded-dir basename that
	// parent did NOT exempt, parent's results may have excluded valid matches.
	if rules.ExcludeNoise && normalizeRuleDir(rules.ScopeDir) == "" {
		for _, nr := range defaultNoiseExclusions {
			if nr.keyword != "" && strings.Contains(childLow, nr.keyword) && !strings.Contains(parentLow, nr.keyword) {
				return false
			}
		}
	}
	for _, dir := range rules.ExcludeDirs {
		if clean := normalizeRuleDir(dir); clean != "" {
			base := strings.ToLower(filepath.Base(clean))
			if len(base) >= 2 && strings.Contains(childLow, base) && !strings.Contains(parentLow, base) {
				return false
			}
		}
	}
	return true
}

// EnglishFuzzyAnchorMode controls how tightly the first expanded English token
// is anchored in Everything wildcard queries.
type EnglishFuzzyAnchorMode int

const (
	// EnglishFuzzyUnanchored generates "*a*b*c*d*" (matches anywhere in filename).
	EnglishFuzzyUnanchored EnglishFuzzyAnchorMode = iota
	// EnglishFuzzyAnchor1 generates "a*b*c*d*" (anchors first letter of filename).
	EnglishFuzzyAnchor1
	// EnglishFuzzyAnchor3 generates "abc*d*" (anchors first 3 consecutive letters).
	EnglishFuzzyAnchor3
)

// BuildEverythingEnglishFuzzyQuery constructs an Everything wildcard subsequence
// query for pure-ASCII English fuzzy queries requiring >= 3 consecutive matched
// characters (so single tokens < 4 chars stay exact-substring only).
func BuildEverythingEnglishFuzzyQuery(rawQuery string, rules FileSearchRules, mode EnglishFuzzyAnchorMode) (string, bool) {
	trimmed := strings.TrimSpace(rawQuery)
	if trimmed == "" {
		return "", false
	}
	if strings.ContainsAny(trimmed, `\/|<>*"`) || strings.Contains(strings.ToLower(trimmed), "regex:") {
		return "", false
	}
	if !isPureASCIIQuery(trimmed) {
		return "", false
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return "", false
	}
	scope := normalizeRuleDir(rules.ScopeDir)
	// Require >= 4 chars for fuzzy expansion (a 3-char token with >=3 consecutive
	// matched chars is already an exact contiguous substring).
	minTokLen := 4

	out := make([]string, 0, len(fields))
	expanded := false
	for _, tok := range fields {
		if strings.ContainsRune(tok, ':') || strings.HasPrefix(tok, "!") || strings.HasPrefix(tok, ".") {
			out = append(out, tok)
			continue
		}
		low := strings.ToLower(tok)
		if len(fields) > 1 && commonFileExtWords[low] {
			out = append(out, tok)
			continue
		}
		if len(tok) >= minTokLen && len(tok) <= 24 && isEnglishFuzzyToken(tok) {
			tokMode := EnglishFuzzyUnanchored
			if !expanded {
				tokMode = mode
			}
			out = append(out, wildcardSubsequence(low, tokMode))
			expanded = true
		} else {
			out = append(out, tok)
		}
	}
	if !expanded {
		return "", false
	}
	joined := strings.Join(out, " ")
	if scope != "" {
		if !strings.HasSuffix(scope, `\`) {
			scope += `\`
		}
		return `path:"` + scope + `" <` + joined + `>`, true
	}
	return appendEverythingExclusions(joined, trimmed, rules), true
}

func isEnglishFuzzyToken(tok string) bool {
	hasLetter := false
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			hasLetter = true
		case (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_':
		default:
			return false
		}
	}
	return hasLetter
}

func wildcardSubsequence(s string, mode EnglishFuzzyAnchorMode) string {
	var b strings.Builder
	b.Grow(len(s)*2 + 1)
	if mode == EnglishFuzzyAnchor3 && len(s) >= 4 {
		b.WriteString(s[:3])
		b.WriteByte('*')
		for i := 3; i < len(s); i++ {
			b.WriteByte(s[i])
			b.WriteByte('*')
		}
		return b.String()
	}
	if mode == EnglishFuzzyUnanchored {
		b.WriteByte('*')
		if len(s) >= 4 {
			// Keep the first 3 chars contiguous ("*doc*k*e*x*e*") so Everything's
			// literal filter prunes 99%+ of filenames before wildcard matching.
			b.WriteString(s[:3])
			b.WriteByte('*')
			for i := 3; i < len(s); i++ {
				b.WriteByte(s[i])
				b.WriteByte('*')
			}
			return b.String()
		}
	}
	for i := 0; i < len(s); i++ {
		b.WriteByte(s[i])
		b.WriteByte('*')
	}
	return b.String()
}

func appendEverythingExclusions(baseQuery, rawTrimmed string, rules FileSearchRules) string {
	lowRaw := strings.ToLower(rawTrimmed)
	clauses := []string{baseQuery}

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
		sc := scoreFileItem(it, qLow, qTokens, asciiQuery, priorityPrefixes, rules.Usage, now)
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

func scoreFileItem(it FileSearchItem, qLow string, qTokens []string, asciiQuery bool, priorityPrefixes []string, usage map[string]FileUsageStat, nowUnix int64) int {
	score := 0
	nameLow := fastToLowerASCII(it.Name)
	extLow := ""
	stemLow := nameLow
	if dot := strings.LastIndexByte(nameLow, '.'); dot >= 0 {
		extLow = nameLow[dot:]
		stemLow = nameLow[:dot]
	}
	pathLow := fastToLowerASCII(it.Path)
	dirLow := fastToLowerASCII(it.Dir)

	// 1. Filename match quality (exact > prefix > substring > English fuzzy > Pinyin).
	if qLow != "" {
		switch {
		case nameLow == qLow || stemLow == qLow:
			score += 56
		case strings.HasPrefix(nameLow, qLow):
			score += 42
		case strings.Contains(nameLow, qLow):
			if idx := strings.Index(nameLow, qLow); idx > 0 && isASCIIWordStart(it.Name, idx) {
				score += 34
			} else {
				score += 28
			}
		default:
			matchedTokens := 0
			for _, tok := range qTokens {
				if tok != "" && !strings.ContainsRune(tok, ':') && !strings.HasPrefix(tok, "!") && strings.Contains(nameLow, tok) {
					matchedTokens++
				}
			}
			if matchedTokens == len(qTokens) && matchedTokens > 0 {
				score += 26
			} else if asciiQuery {
				if fzScore, ok := scoreEnglishFuzzyPrepared(it.Name, nameLow, stemLow, qTokens); ok {
					// Map 22..68 fuzzy quality into 12..36 ranking boost.
					score += 10 + (fzScore-20)*26/48
				} else if matchedTokens > 0 {
					score += matchedTokens * 10
				} else if containsHanzi(it.Name) {
					// Filename matched via Pinyin regex rather than incidental substring.
					score += 20
				}
			} else if matchedTokens > 0 {
				score += matchedTokens * 10
			}
		}
	}

	// 2. Priority directory boost (strongest for the priority folder itself and shallow files).
	// Both pathLow/dirLow and pref are already lowercase (pref ends with '\').
	for _, pref := range priorityPrefixes {
		prefNoSlash := pref[:len(pref)-1]
		if pathLow == prefNoSlash {
			score += 40
			break
		}
		if strings.HasPrefix(pathLow, pref) {
			if dirLow == prefNoSlash || dirLow == pref {
				score += 38
			} else {
				rel := strings.Trim(strings.TrimPrefix(dirLow, pref), `\`)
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
	if len(usage) > 0 {
		score += fileUsageBoostLower(pathLow, qLow, usage, nowUnix)
	}
	return score
}

func fileUsageBoost(rawPath, qLow string, usage map[string]FileUsageStat, nowUnix int64) int {
	if rawPath == "" || len(usage) == 0 {
		return 0
	}
	return fileUsageBoostLower(strings.ToLower(filepath.Clean(rawPath)), qLow, usage, nowUnix)
}

// fastToLowerASCII avoids allocating when s is already lowercase ASCII (the
// common case for most filenames and paths).
func fastToLowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			return strings.ToLower(s)
		}
		if c >= 'A' && c <= 'Z' {
			b := make([]byte, len(s))
			copy(b, s[:i])
			for j := i; j < len(s); j++ {
				ch := s[j]
				if ch >= 0x80 {
					return strings.ToLower(s)
				}
				if ch >= 'A' && ch <= 'Z' {
					ch += 'a' - 'A'
				}
				b[j] = ch
			}
			return string(b)
		}
	}
	return s
}

func fileUsageBoostLower(pathLow, qLow string, usage map[string]FileUsageStat, nowUnix int64) int {
	if pathLow == "" || len(usage) == 0 {
		return 0
	}
	stat, ok := usage[pathLow]
	if !ok {
		if strings.Contains(pathLow, `\\`) || strings.Contains(pathLow, "/.") || strings.HasSuffix(pathLow, `\`) {
			clean := filepath.Clean(pathLow)
			if clean != pathLow {
				stat, ok = usage[clean]
			}
		}
	}
	if !ok || stat.Count <= 0 {
		return 0
	}
	freq := math.Min(65, math.Log2(float64(stat.Count)+1)*16+math.Min(16, float64(stat.Count)*2))
	ageHours := float64(max(0, nowUnix-stat.LastUsed)) / 3600.0
	recency := 1.0
	switch {
	case ageHours < 2:
		recency = 16
	case ageHours < 24:
		recency = 12
	case ageHours < 168:
		recency = 8
	case ageHours < 720:
		recency = 4
	}
	queryBonus := 0.0
	if qLow != "" && len(stat.Queries) > 0 {
		if c := stat.Queries[qLow]; c > 0 {
			queryBonus = math.Min(80, 36+math.Log2(float64(c)+1)*20)
		} else {
			bestPref := 0
			for lq, c := range stat.Queries {
				if c <= 0 || lq == "" {
					continue
				}
				if strings.HasPrefix(lq, qLow) || strings.HasPrefix(qLow, lq) {
					if c > bestPref {
						bestPref = c
					}
				}
			}
			if bestPref > 0 {
				queryBonus = math.Min(45, 18+math.Log2(float64(bestPref)+1)*12)
			}
		}
	}
	return int(math.Round(freq + recency + queryBonus))
}

// CollectMatchingFrequentFiles recalls frequently clicked local files matching
// rawQuery (by literal name, English fuzzy, or learned query affinity) that
// still exist on disk, so older frequently-used files are never lost past
// Everything's first page.
func CollectMatchingFrequentFiles(rawQuery string, rules FileSearchRules, existing map[string]bool, maxInject int) []FileSearchItem {
	qLow := strings.ToLower(strings.TrimSpace(rawQuery))
	if qLow == "" || len(rules.Usage) == 0 || maxInject <= 0 {
		return nil
	}
	if strings.ContainsAny(qLow, `\/|<>*"`) || strings.Contains(qLow, "regex:") || strings.ContainsRune(qLow, ':') {
		return nil
	}
	scopePrefix := ""
	if scope := normalizeRuleDir(rules.ScopeDir); scope != "" {
		scopePrefix = strings.ToLower(scope)
		if !strings.HasSuffix(scopePrefix, `\`) {
			scopePrefix += `\`
		}
	}
	nowUnix := time.Now().Unix()

	type cand struct {
		path  string
		boost int
	}
	var cands []cand
	for lowPath, st := range rules.Usage {
		if st.Count <= 0 || existing[lowPath] {
			continue
		}
		if scopePrefix != "" && !strings.HasPrefix(lowPath, scopePrefix) {
			continue
		}
		rawPath := st.RawPath
		if rawPath == "" {
			rawPath = lowPath
		}
		base := filepath.Base(rawPath)
		if base == "" || base == "." || base == `\` {
			continue
		}
		matched := HasLiteralFileMatch(base, qLow)
		if !matched && isPureASCIIQuery(qLow) {
			_, matched = ScoreEnglishFuzzy(base, qLow)
		}
		if !matched && len(st.Queries) > 0 {
			for lq, c := range st.Queries {
				if c > 0 && lq != "" && (lq == qLow || strings.HasPrefix(lq, qLow) || (len(lq) >= 2 && strings.HasPrefix(qLow, lq))) {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		cands = append(cands, cand{
			path:  rawPath,
			boost: fileUsageBoost(rawPath, qLow, rules.Usage, nowUnix),
		})
	}
	if len(cands) == 0 {
		return nil
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].boost > cands[j].boost })
	if len(cands) > maxInject*2 {
		cands = cands[:maxInject*2]
	}

	out := make([]FileSearchItem, 0, min(maxInject, len(cands)))
	for _, c := range cands {
		if len(out) >= maxInject {
			break
		}
		meta, ok := statFrequentPathCached(c.path)
		if !ok {
			continue
		}
		out = append(out, FileSearchItem{
			Name:       filepath.Base(c.path),
			Dir:        filepath.Dir(c.path),
			Path:       c.path,
			IsDir:      meta.isDir,
			Size:       meta.size,
			ModifiedAt: meta.modAt,
		})
	}
	return out
}

type cachedFrequentStat struct {
	exists bool
	isDir  bool
	size   int64
	modAt  int64
	at     time.Time
}

var (
	frequentStatMu    sync.RWMutex
	frequentStatCache = make(map[string]cachedFrequentStat, 256)
)

const frequentStatCacheTTL = 20 * time.Second

func statFrequentPathCached(path string) (cachedFrequentStat, bool) {
	key := fastToLowerASCII(path)
	now := time.Now()
	frequentStatMu.RLock()
	ent, ok := frequentStatCache[key]
	frequentStatMu.RUnlock()
	if ok && now.Sub(ent.at) < frequentStatCacheTTL {
		return ent, ent.exists
	}

	info, err := os.Stat(path)
	var next cachedFrequentStat
	next.at = now
	if err == nil {
		next.exists = true
		next.isDir = info.IsDir()
		if next.isDir {
			next.size = -1
		} else {
			next.size = info.Size()
		}
		next.modAt = info.ModTime().Unix()
	}
	frequentStatMu.Lock()
	if len(frequentStatCache) >= 512 {
		clear(frequentStatCache)
	}
	frequentStatCache[key] = next
	frequentStatMu.Unlock()
	return next, next.exists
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

// HasLiteralFileMatch reports whether filename contains every literal search
// token of rawQuery as a contiguous case-insensitive substring.
func HasLiteralFileMatch(name, rawQuery string) bool {
	return hasLiteralFileMatchMode(name, rawQuery, false)
}

// HasStrongLiteralFileMatch reports whether filename contains every literal
// search token at a word/prefix boundary (ignoring incidental mid-word hits
// like "pjson" buried inside "AppJsonBodyReader.java").
func HasStrongLiteralFileMatch(name, rawQuery string) bool {
	return hasLiteralFileMatchMode(name, rawQuery, true)
}

func hasLiteralFileMatchMode(name, rawQuery string, requireBoundary bool) bool {
	qLow := strings.ToLower(strings.TrimSpace(rawQuery))
	if qLow == "" {
		return false
	}
	nameLow := strings.ToLower(name)
	matchTok := func(tok string) bool {
		if !requireBoundary {
			return strings.Contains(nameLow, tok)
		}
		for pos := 0; pos < len(nameLow); {
			idx := strings.Index(nameLow[pos:], tok)
			if idx < 0 {
				return false
			}
			abs := pos + idx
			if abs == 0 || isASCIIWordStart(name, abs) {
				return true
			}
			pos = abs + 1
		}
		return false
	}
	if matchTok(qLow) {
		return true
	}
	tokens := strings.Fields(qLow)
	if len(tokens) <= 1 {
		return false
	}
	checked := 0
	for _, tok := range tokens {
		if strings.ContainsRune(tok, ':') || strings.HasPrefix(tok, "!") {
			continue
		}
		checked++
		if !matchTok(tok) {
			return false
		}
	}
	return checked > 0
}

func isASCIIAlphaNumByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isASCIIUpperByte(b byte) bool { return b >= 'A' && b <= 'Z' }
func isASCIILowerByte(b byte) bool { return b >= 'a' && b <= 'z' }
func isASCIIDigitByte(b byte) bool { return b >= '0' && b <= '9' }

// isASCIIWordStart reports whether byte index i in s starts a word, camelCase
// segment, acronym boundary (e.g. XMLParser -> P), or letter/digit transition.
func isASCIIWordStart(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	c := s[i]
	if !isASCIIAlphaNumByte(c) {
		return false
	}
	if i == 0 {
		return true
	}
	prev := s[i-1]
	if !isASCIIAlphaNumByte(prev) {
		return true
	}
	if isASCIIUpperByte(c) && isASCIILowerByte(prev) {
		return true
	}
	if isASCIIUpperByte(c) && isASCIIUpperByte(prev) && i+1 < len(s) && isASCIILowerByte(s[i+1]) {
		return true
	}
	if isASCIIDigitByte(c) != isASCIIDigitByte(prev) {
		return true
	}
	return false
}

// ScoreEnglishFuzzy scores an English filename against a pure-ASCII query using
// optimal O(m*n) subsequence DP with word-boundary, camelCase, separator, and
// consecutive-run weighting. Returns (score, true) when quality passes noise gating.
type fuzzyDPScratch struct {
	dp     []int32
	parent []int16
}

var fuzzyDPPool = sync.Pool{
	New: func() any {
		return &fuzzyDPScratch{
			dp:     make([]int32, 0, 2048),
			parent: make([]int16, 0, 2048),
		}
	},
}

func scoreEnglishFuzzyPrepared(name, nameLow, stemLow string, tokens []string) (int, bool) {
	if len(tokens) == 0 {
		return 0, false
	}
	total := 0
	counted := 0
	for _, tok := range tokens {
		if strings.ContainsRune(tok, ':') || strings.HasPrefix(tok, "!") {
			continue
		}
		sc, ok := scoreEnglishFuzzyToken(name, nameLow, stemLow, tok)
		if !ok {
			return 0, false
		}
		total += sc
		counted++
	}
	if counted == 0 {
		return 0, false
	}
	return total / counted, true
}

func ScoreEnglishFuzzy(name, query string) (int, bool) {
	qLow := strings.ToLower(strings.TrimSpace(query))
	if qLow == "" {
		return 0, false
	}
	nameLow := strings.ToLower(name)
	extLow := strings.ToLower(filepath.Ext(nameLow))
	stemLow := strings.TrimSuffix(nameLow, extLow)

	tokens := strings.Fields(qLow)
	return scoreEnglishFuzzyPrepared(name, nameLow, stemLow, tokens)
}

func scoreEnglishFuzzyToken(name, nameLow, stemLow, tok string) (int, bool) {
	if tok == "" {
		return 0, false
	}
	if nameLow == tok || stemLow == tok {
		return 100, true
	}
	if strings.HasPrefix(nameLow, tok) {
		return 88, true
	}
	if idx := strings.Index(nameLow, tok); idx >= 0 {
		if isASCIIWordStart(name, idx) {
			return 78, true
		}
		return 70, true
	}
	m := len(tok)
	n := len(nameLow)
	// Non-contiguous English fuzzy matching requires >= 3 consecutive matched
	// characters (so a token must be at least 4 chars; <= 3 chars is exact-only).
	if m < 4 || m > 32 || n == 0 || n > 180 {
		return 0, false
	}
	// Fast O(n) subsequence pre-check.
	ti := 0
	for i := 0; i < n && ti < m; i++ {
		if nameLow[i] == tok[ti] {
			ti++
		}
	}
	if ti < m {
		return 0, false
	}

	var wordStartArr [180]bool
	wordStart := wordStartArr[:n]
	for i := 0; i < n; i++ {
		wordStart[i] = isASCIIWordStart(name, i)
	}

	const negInf int32 = -1 << 20
	need := m * n
	scratch := fuzzyDPPool.Get().(*fuzzyDPScratch)
	if cap(scratch.dp) < need {
		scratch.dp = make([]int32, need)
		scratch.parent = make([]int16, need)
	}
	dp := scratch.dp[:need]
	parent := scratch.parent[:need]
	defer fuzzyDPPool.Put(scratch)
	for i := range dp {
		dp[i] = negInf
		parent[i] = -1
	}

	charBonus := func(i int) int32 {
		b := int32(6)
		if i == 0 {
			b += 16
		} else if wordStart[i] {
			b += 12
		}
		return b
	}

	// Row 0.
	for i := 0; i < n; i++ {
		if nameLow[i] == tok[0] {
			pen := int32(i / 3)
			if pen > 10 {
				pen = 10
			}
			dp[i] = charBonus(i) - pen
		}
	}

	// Rows 1..m-1 in O(m*n).
	for t := 1; t < m; t++ {
		row := t * n
		prevRow := (t - 1) * n
		bestGapScore := negInf
		bestGapIdx := -1
		for i := t; i < n; i++ {
			if i >= 2 && dp[prevRow+i-2] > bestGapScore {
				bestGapScore = dp[prevRow+i-2]
				bestGapIdx = i - 2
			}
			if nameLow[i] != tok[t] {
				continue
			}
			cb := charBonus(i)
			best := negInf
			bestPrev := int16(-1)
			if prev := dp[prevRow+i-1]; prev > negInf/2 {
				cand := prev + cb + 12
				if wordStart[i-1] || (t >= 2 && int(parent[prevRow+i-1]) == i-2) {
					cand += 4
				}
				best = cand
				bestPrev = int16(i - 1)
			}
			if bestGapScore > negInf/2 {
				gapPen := int32(4)
				if gap := i - bestGapIdx - 1; gap > 8 {
					gapPen += int32(min(6, (gap-8)/2))
				}
				cand := bestGapScore + cb - gapPen
				if cand > best {
					best = cand
					bestPrev = int16(bestGapIdx)
				}
			}
			dp[row+i] = best
			parent[row+i] = bestPrev
		}
	}

	lastRow := (m - 1) * n
	endIdx := -1
	bestEnd := negInf
	for i := m - 1; i < n; i++ {
		if dp[lastRow+i] > bestEnd {
			bestEnd = dp[lastRow+i]
			endIdx = i
		}
	}
	if endIdx < 0 || bestEnd <= negInf/2 {
		return 0, false
	}

	// Reconstruct matched positions to apply crisp quality & span gating.
	var posArr [32]int
	pos := posArr[:m]
	cur := endIdx
	for t := m - 1; t >= 0; t-- {
		if cur < 0 {
			return 0, false
		}
		pos[t] = cur
		cur = int(parent[t*n+cur])
	}

	span := pos[m-1] - pos[0] + 1
	gaps := 0
	consec := 0
	boundaries := 0
	maxRun := 1
	curRun := 1
	curRunStart := 0
	runsGe3 := 0
	singletons := 0
	nonBoundarySingletons := 0
	finishRun := func() {
		if curRun >= 3 {
			runsGe3++
		} else if curRun == 1 {
			singletons++
			if !wordStart[pos[curRunStart]] {
				nonBoundarySingletons++
			}
		}
	}
	for k := 0; k < m; k++ {
		if wordStart[pos[k]] {
			boundaries++
		}
		if k > 0 {
			if pos[k] == pos[k-1]+1 {
				consec++
				curRun++
				if curRun > maxRun {
					maxRun = curRun
				}
			} else {
				finishRun()
				gaps++
				curRun = 1
				curRunStart = k
			}
		}
	}
	finishRun()

	// Quality gate: English fuzzy matching requires at least one contiguous run
	// of >= 3 consecutive matched characters, allows at most 2 isolated 1-char
	// matches (which must sit on word/camelCase boundaries), and rejects loose noise.
	if maxRun < 3 {
		return 0, false
	}
	if nonBoundarySingletons > 0 || singletons > 2 {
		return 0, false
	}
	if span > m*7+14 && boundaries < 2 {
		return 0, false
	}

	startBonus := 0
	switch {
	case pos[0] == 0:
		startBonus = 12
	case wordStart[pos[0]]:
		startBonus = 6
	default:
		startBonus = -min(8, pos[0]/3)
	}
	score := 16 + startBonus + boundaries*4 + consec*3 + runsGe3*6 - singletons*6 - gaps*5 - min(14, (span-m)/2)
	if score < 22 {
		score = 22
	}
	if score > 68 {
		score = 68
	}
	return score, true
}
