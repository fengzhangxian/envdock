package winsys

import (
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	maxPinyinExpandedTokens = 3
	maxPinyinExpandedRunes  = 11000
	maxPinyinFullSyllables  = 6
	maxPinyinMixedPieces    = 5
	maxPinyinInitialLen     = 6
)

var (
	pinyinInitOnce   sync.Once
	pinyinExactSyl   map[string]string
	pinyinFuzzySyl   map[string]string
	pinyinInitialMap [26]string
	pinyinConsonant2 map[string]string
	pinyinValidFuzzy map[string]bool
	pinyinMaxSylLen  int

	// Reverse lookup tables for sub-millisecond in-memory Hanzi pinyin matching.
	hanziFuzzySyls   map[rune][]string
	hanziInitMask    map[rune]uint32
	hanziFuzzyIMask  map[rune]uint32
	hanziCons2Mask   map[rune]uint8
)

const (
	hanziCons2ZH uint8 = 1 << 0
	hanziCons2CH uint8 = 1 << 1
	hanziCons2SH uint8 = 1 << 2
)

// commonFileExtWords are 3-4 letter non-pinyin extensions that should remain
// literal when paired with another search term (e.g. "zb docx", "zhoubao pdf").
var commonFileExtWords = map[string]bool{
	"apk": true, "avi": true, "bat": true, "cfg": true, "cmd": true, "conf": true,
	"css": true, "csv": true, "dll": true, "dmg": true, "doc": true, "docx": true,
	"exe": true, "flac": true, "gif": true, "htm": true, "html": true, "ico": true,
	"ini": true, "iso": true, "java": true, "jpeg": true, "jpg": true, "json": true,
	"jsx": true, "lnk": true, "log": true, "mkv": true, "mov": true, "mp3": true,
	"mp4": true, "msi": true, "pdf": true, "png": true, "ppt": true, "pptx": true,
	"ps1": true, "rar": true, "sql": true, "svg": true, "tar": true, "tsx": true,
	"txt": true, "wav": true, "webp": true, "xls": true, "xlsx": true, "xml": true,
	"yaml": true, "yml": true, "zip": true,
}

func normalizeFuzzyPinyinSyllable(s string) string {
	s = strings.ReplaceAll(s, "v", "u")
	switch {
	case strings.HasPrefix(s, "zh"), strings.HasPrefix(s, "ch"), strings.HasPrefix(s, "sh"):
		s = s[:1] + s[2:]
	case strings.HasPrefix(s, "l"):
		s = "n" + s[1:]
	}
	if strings.HasSuffix(s, "ing") || strings.HasSuffix(s, "eng") || strings.HasSuffix(s, "ang") || strings.HasSuffix(s, "ong") {
		s = s[:len(s)-1]
	}
	return s
}

func initPinyinTables() {
	pinyinInitOnce.Do(func() {
		exactSets := make(map[string]map[rune]struct{}, 420)
		fuzzySets := make(map[string]map[rune]struct{}, 360)
		var initSets [26]map[rune]struct{}
		cons2Sets := map[string]map[rune]struct{}{
			"zh": make(map[rune]struct{}),
			"ch": make(map[rune]struct{}),
			"sh": make(map[rune]struct{}),
		}
		revFuzzy := make(map[rune]map[string]struct{}, 7000)
		revInit := make(map[rune]uint32, 7000)
		revFuzzyInit := make(map[rune]uint32, 7000)
		revCons2 := make(map[rune]uint8, 7000)

		addReading := func(syl string, ch rune) {
			if syl == "" {
				return
			}
			if len(syl) > pinyinMaxSylLen {
				pinyinMaxSylLen = len(syl)
			}
			if exactSets[syl] == nil {
				exactSets[syl] = make(map[rune]struct{})
			}
			exactSets[syl][ch] = struct{}{}

			fz := normalizeFuzzyPinyinSyllable(syl)
			if fuzzySets[fz] == nil {
				fuzzySets[fz] = make(map[rune]struct{})
			}
			fuzzySets[fz][ch] = struct{}{}
			if revFuzzy[ch] == nil {
				revFuzzy[ch] = make(map[string]struct{}, 2)
			}
			revFuzzy[ch][fz] = struct{}{}
			if len(fz) > 0 && fz[0] >= 'a' && fz[0] <= 'z' {
				revFuzzyInit[ch] |= 1 << (fz[0] - 'a')
			}

			c0 := syl[0]
			if c0 >= 'a' && c0 <= 'z' {
				idx := c0 - 'a'
				if initSets[idx] == nil {
					initSets[idx] = make(map[rune]struct{})
				}
				initSets[idx][ch] = struct{}{}
				revInit[ch] |= 1 << idx
				revFuzzyInit[ch] |= 1 << idx
			}
			switch {
			case strings.HasPrefix(syl, "zh") || strings.HasPrefix(syl, "z"):
				cons2Sets["zh"][ch] = struct{}{}
				revCons2[ch] |= hanziCons2ZH
			case strings.HasPrefix(syl, "ch") || strings.HasPrefix(syl, "c"):
				cons2Sets["ch"][ch] = struct{}{}
				revCons2[ch] |= hanziCons2CH
			case strings.HasPrefix(syl, "sh") || strings.HasPrefix(syl, "s"):
				cons2Sets["sh"][ch] = struct{}{}
				revCons2[ch] |= hanziCons2SH
			}
		}

		for _, grp := range strings.Split(pinyinSyllablesData, "|") {
			syl, chars, ok := strings.Cut(grp, ":")
			if !ok || syl == "" || chars == "" {
				continue
			}
			for _, ch := range chars {
				addReading(syl, ch)
			}
		}
		for ch, extras := range pinyinPolyphones {
			for _, syl := range extras {
				addReading(syl, ch)
			}
		}

		toSortedString := func(set map[rune]struct{}) string {
			if len(set) == 0 {
				return ""
			}
			runes := make([]rune, 0, len(set))
			for r := range set {
				runes = append(runes, r)
			}
			sort.Slice(runes, func(i, j int) bool { return runes[i] < runes[j] })
			return string(runes)
		}

		pinyinExactSyl = make(map[string]string, len(exactSets))
		for k, v := range exactSets {
			pinyinExactSyl[k] = toSortedString(v)
		}
		pinyinFuzzySyl = make(map[string]string, len(fuzzySets))
		pinyinValidFuzzy = make(map[string]bool, len(fuzzySets))
		for k, v := range fuzzySets {
			pinyinFuzzySyl[k] = toSortedString(v)
			pinyinValidFuzzy[k] = true
		}
		for i := 0; i < 26; i++ {
			pinyinInitialMap[i] = toSortedString(initSets[i])
		}
		pinyinConsonant2 = make(map[string]string, len(cons2Sets))
		for k, v := range cons2Sets {
			pinyinConsonant2[k] = toSortedString(v)
		}
		hanziFuzzySyls = make(map[rune][]string, len(revFuzzy))
		for ch, set := range revFuzzy {
			list := make([]string, 0, len(set))
			for s := range set {
				list = append(list, s)
			}
			sort.Strings(list)
			hanziFuzzySyls[ch] = list
		}
		hanziInitMask = revInit
		hanziFuzzyIMask = revFuzzyInit
		hanziCons2Mask = revCons2
	})
}

func isASCIIWord(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

// ExpandEverythingPinyinQuery augments plain ASCII tokens in an Everything
// search query with inline regex: alternatives for full Pinyin, fuzzy Pinyin
// sounds (zh/z, ch/c, sh/s, in/ing, l/n, v/u), polyphones, mixed Pinyin +
// initials (e.g. "zhoub" -> "周报"), and initials (e.g. "zb" -> "周报",
// "wxkfgj" -> "微信开发者工具"). Native Everything syntax (regex:, |, <, >,
// quotes, wildcards, modifiers like ext:pdf) is preserved untouched.
var (
	pinyinExpandCacheMu sync.RWMutex
	pinyinExpandCache   = make(map[string]string, 256)
)

func ExpandEverythingPinyinQuery(rawQuery string) string {
	trimmed := strings.TrimSpace(rawQuery)
	if trimmed == "" {
		return trimmed
	}
	// Do not interfere when the user already wrote advanced Everything expressions.
	if strings.ContainsAny(trimmed, `|<>"*?\/`) || strings.Contains(strings.ToLower(trimmed), "regex:") {
		return trimmed
	}
	if len(trimmed) <= 128 {
		pinyinExpandCacheMu.RLock()
		cached, ok := pinyinExpandCache[trimmed]
		pinyinExpandCacheMu.RUnlock()
		if ok {
			return cached
		}
	}
	initPinyinTables()

	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return trimmed
	}

	out := make([]string, 0, len(fields))
	expandedCount := 0
	totalRunes := 0
	changed := false

	for _, tok := range fields {
		if expandedCount >= maxPinyinExpandedTokens || totalRunes >= maxPinyinExpandedRunes {
			out = append(out, tok)
			continue
		}
		// Keep Everything modifiers (ext:pdf, dm:today, file:, !exclude, .ext) verbatim.
		if strings.ContainsRune(tok, ':') || strings.HasPrefix(tok, "!") || strings.HasPrefix(tok, ".") {
			out = append(out, tok)
			totalRunes += utf8.RuneCountInString(tok)
			continue
		}
		low := strings.ToLower(tok)
		if len(fields) > 1 && commonFileExtWords[low] {
			out = append(out, tok)
			totalRunes += utf8.RuneCountInString(tok)
			continue
		}

		exp, ok := expandTokenForEverything(tok)
		expRunes := 0
		if ok {
			expRunes = utf8.RuneCountInString(exp)
		}
		if ok && totalRunes+expRunes <= maxPinyinExpandedRunes {
			out = append(out, exp)
			expandedCount++
			totalRunes += expRunes
			changed = true
		} else {
			out = append(out, tok)
			totalRunes += utf8.RuneCountInString(tok)
		}
	}

	result := trimmed
	if changed {
		result = strings.Join(out, " ")
	}
	if len(trimmed) <= 128 {
		pinyinExpandCacheMu.Lock()
		if len(pinyinExpandCache) >= 256 {
			clear(pinyinExpandCache)
		}
		pinyinExpandCache[trimmed] = result
		pinyinExpandCacheMu.Unlock()
	}
	return result
}

func expandTokenForEverything(tok string) (string, bool) {
	if isASCIIWord(tok) {
		branches := buildPinyinRegexBranches(strings.ToLower(tok))
		if len(branches) == 0 {
			return tok, false
		}
		return formatEverythingOrGroup(tok, branches), true
	}

	// Support mixed tokens such as "zhoubao.docx", "zb2026", or "项目fa" by
	// splitting at ASCII-letter vs non-letter boundaries while keeping ".ext" literal.
	// Guard: dotted filenames like "geek.exe", "code.exe", "bin.exe", "main.go"
	// only expand when the stem is a valid multi-syllable full Pinyin phrase (e.g.
	// "zhoubao.docx" -> [zhou, bao]); English filenames stay intact and literal.
	parts := splitMixedToken(tok)
	if len(parts) <= 1 {
		return tok, false
	}
	hasDotSuffix := false
	for _, p := range parts {
		if strings.HasPrefix(p.text, ".") {
			hasDotSuffix = true
			break
		}
	}
	out := make([]string, 0, len(parts))
	expanded := false
	for _, p := range parts {
		if p.expandable && !expanded {
			low := strings.ToLower(p.text)
			var branches []string
			if hasDotSuffix {
				branches = buildFullPinyinOnlyBranches(low, 2)
			} else {
				branches = buildPinyinRegexBranches(low)
			}
			if len(branches) > 0 {
				out = append(out, formatEverythingOrGroup(p.text, branches))
				expanded = true
				continue
			}
		}
		out = append(out, p.text)
	}
	if !expanded {
		return tok, false
	}
	return strings.Join(out, " "), true
}

func buildFullPinyinOnlyBranches(low string, minSyllables int) []string {
	if len(low) < 2 || len(low) > 20 {
		return nil
	}
	fullSegs := segmentFullPinyin(low, 2)
	if len(fullSegs) == 0 {
		return nil
	}
	var branches []string
	seen := make(map[string]bool, 2)
	for _, seg := range fullSegs {
		if len(seg) < minSyllables || len(seg) > maxPinyinFullSyllables {
			continue
		}
		classes := make([]string, 0, len(seg))
		ok := true
		for _, syl := range seg {
			chars := pinyinFuzzySyl[normalizeFuzzyPinyinSyllable(syl)]
			if chars == "" {
				ok = false
				break
			}
			classes = append(classes, chars)
		}
		if ok {
			rx := joinCharClasses(classes, ".{0,2}")
			if rx != "" && !seen[rx] {
				seen[rx] = true
				branches = append(branches, rx)
			}
		}
	}
	return branches
}

type tokenPart struct {
	text       string
	expandable bool
}

func splitMixedToken(tok string) []tokenPart {
	// Preserve hyphenated / underscored identifiers (e.g. "app-config", "user_id") as literal.
	if strings.ContainsAny(tok, "-_") {
		return []tokenPart{{text: tok}}
	}
	runes := []rune(tok)
	var parts []tokenPart
	i := 0
	for i < len(runes) {
		r := runes[i]
		// Keep dotted suffix (e.g. ".docx", ".md") intact and non-expandable.
		if r == '.' {
			j := i + 1
			for j < len(runes) && ((runes[j] >= 'a' && runes[j] <= 'z') || (runes[j] >= 'A' && runes[j] <= 'Z') || (runes[j] >= '0' && runes[j] <= '9')) {
				j++
			}
			parts = append(parts, tokenPart{text: string(runes[i:j]), expandable: false})
			i = j
			continue
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			j := i + 1
			for j < len(runes) && ((runes[j] >= 'a' && runes[j] <= 'z') || (runes[j] >= 'A' && runes[j] <= 'Z')) {
				j++
			}
			word := string(runes[i:j])
			parts = append(parts, tokenPart{
				text:       word,
				expandable: len(word) >= 2 && !commonFileExtWords[strings.ToLower(word)],
			})
			i = j
			continue
		}
		// Digits or CJK / other characters stay literal.
		j := i + 1
		for j < len(runes) {
			nr := runes[j]
			if nr == '.' || (nr >= 'a' && nr <= 'z') || (nr >= 'A' && nr <= 'Z') {
				break
			}
			if unicode.IsSpace(nr) {
				break
			}
			j++
		}
		parts = append(parts, tokenPart{text: string(runes[i:j]), expandable: false})
		i = j
	}
	return parts
}

func formatEverythingOrGroup(literal string, regexBranches []string) string {
	var b strings.Builder
	b.WriteByte('<')
	b.WriteString(literal)
	for _, rx := range regexBranches {
		b.WriteString("|regex:")
		b.WriteString(rx)
	}
	b.WriteByte('>')
	return b.String()
}

// buildPinyinRegexBranches converts a lowercase ASCII word into up to 3
// Everything-compatible PCRE regex patterns (without outer "regex:" prefix
// and without internal '|' so Everything's outer parser never splits them).
func buildPinyinRegexBranches(low string) []string {
	n := len(low)
	if n < 2 || n > 20 {
		return nil
	}

	var branches []string
	seen := make(map[string]bool, 4)
	addBranch := func(rx string) {
		if rx == "" || seen[rx] {
			return
		}
		seen[rx] = true
		branches = append(branches, rx)
	}

	// 1. Full-syllable segmentation (e.g. "zhoubao" -> [zhou, bao], "fangan" -> [fang, an] & [fan, gan]).
	fullSegs := segmentFullPinyin(low, 2)
	for _, seg := range fullSegs {
		if len(seg) == 0 || len(seg) > maxPinyinFullSyllables {
			continue
		}
		classes := make([]string, 0, len(seg))
		ok := true
		for _, syl := range seg {
			chars := pinyinFuzzySyl[normalizeFuzzyPinyinSyllable(syl)]
			if chars == "" {
				ok = false
				break
			}
			classes = append(classes, chars)
		}
		if ok {
			addBranch(joinCharClasses(classes, ".{0,2}"))
		}
	}

	// 2. Mixed full-syllable + consonant/initial segmentation when full segmentation
	// did not match (e.g. "zhoub" -> [zhou, b], "weixinkf" -> [wei, xin, k, f], "zhb" -> [zh, b]).
	if len(fullSegs) == 0 {
		if mixed := segmentMixedPinyin(low); len(mixed) >= 2 && len(mixed) <= maxPinyinMixedPieces {
			classes := make([]string, 0, len(mixed))
			ok := true
			for _, piece := range mixed {
				chars := charsForMixedPiece(piece)
				if chars == "" {
					ok = false
					break
				}
				classes = append(classes, chars)
			}
			if ok {
				addBranch(joinCharClasses(classes, ".{0,2}"))
			}
		}
	}

	// 3. Pure initials (e.g. "zb" -> 周报/准备, "yt" -> 云台, "wxkfgj" -> 微信开发者工具).
	// Include alongside full-syllable match for 2-3 letter tokens (e.g. "ba" -> 把 / 备案)
	// or whenever full-syllable segmentation did not match.
	// Guard: 4-6 letter English words containing vowels like e/o (geek, code, node,
	// test, tool, note, file, word, host, port) or 5-6 letter words containing a/e/o
	// (docker, chrome, readme, report, deploy, target, format, kernel, schema, socket)
	// should NOT expand into giant multi-hundred-Hanzi initial character classes.
	allowInitials := n <= maxPinyinInitialLen && (len(fullSegs) == 0 || n <= 3)
	if allowInitials && ((n >= 4 && strings.ContainsAny(low, "eo")) || (n >= 5 && strings.ContainsAny(low, "aeo"))) {
		allowInitials = false
	}
	if allowInitials {
		classes := make([]string, 0, n)
		allValid := true
		for i := 0; i < n; i++ {
			c := low[i]
			if c < 'a' || c > 'z' {
				allValid = false
				break
			}
			chars := pinyinInitialMap[c-'a']
			if chars == "" {
				allValid = false
				break
			}
			classes = append(classes, chars)
		}
		if allValid {
			gap := ".{0,2}"
			if n >= 4 {
				gap = ".{0,1}"
			}
			addBranch(joinCharClasses(classes, gap))
		}
	}

	return branches
}

func joinCharClasses(classes []string, gap string) string {
	var b strings.Builder
	for i, cls := range classes {
		if i > 0 && gap != "" {
			b.WriteString(gap)
		}
		b.WriteByte('[')
		b.WriteString(cls)
		b.WriteByte(']')
	}
	return b.String()
}

func isValidPinyinPiece(piece string) bool {
	if piece == "" || piece == "n" {
		return false
	}
	if _, ok := pinyinExactSyl[piece]; ok {
		return true
	}
	// Accept common fuzzy forms such as "lu"/"lve"/"lue"/"zong"/"yinta" syllables.
	if len(piece) >= 2 && pinyinValidFuzzy[normalizeFuzzyPinyinSyllable(piece)] {
		// Guard against accepting non-pinyin ASCII strings like "zl" or "xb":
		// require at least one vowel (a/e/i/o/u/v) in multi-letter syllables.
		if strings.ContainsAny(piece, "aeiouv") {
			return true
		}
	}
	return false
}

// segmentFullPinyin returns up to maxSolutions full-syllable segmentations of low,
// preferring the fewest syllables (longest valid syllables).
func segmentFullPinyin(low string, maxSolutions int) [][]string {
	n := len(low)
	if n == 0 || n > 24 {
		return nil
	}
	// DP: minPieces[i] = min number of syllables to segment low[i:].
	const inf = 1 << 20
	minPieces := make([]int, n+1)
	for i := 0; i < n; i++ {
		minPieces[i] = inf
	}
	minPieces[n] = 0
	for i := n - 1; i >= 0; i-- {
		maxEnd := i + pinyinMaxSylLen
		if maxEnd > n {
			maxEnd = n
		}
		for j := maxEnd; j > i; j-- {
			if minPieces[j] >= inf {
				continue
			}
			if isValidPinyinPiece(low[i:j]) {
				if cand := 1 + minPieces[j]; cand < minPieces[i] {
					minPieces[i] = cand
				}
			}
		}
	}
	if minPieces[0] >= inf || minPieces[0] > maxPinyinFullSyllables {
		return nil
	}

	targetPieces := minPieces[0]
	var solutions [][]string
	var cur []string
	var dfs func(pos int)
	dfs = func(pos int) {
		if len(solutions) >= maxSolutions {
			return
		}
		if pos == n {
			cp := make([]string, len(cur))
			copy(cp, cur)
			solutions = append(solutions, cp)
			return
		}
		remAllowed := targetPieces - len(cur)
		if remAllowed <= 0 {
			return
		}
		maxEnd := pos + pinyinMaxSylLen
		if maxEnd > n {
			maxEnd = n
		}
		for j := maxEnd; j > pos; j-- {
			// Allow up to targetPieces (or targetPieces+1 for ambiguous 2-char splits like "xian" -> xi+an).
			if minPieces[j] > remAllowed-1 {
				continue
			}
			if isValidPinyinPiece(low[pos:j]) {
				cur = append(cur, low[pos:j])
				dfs(j)
				cur = cur[:len(cur)-1]
				if len(solutions) >= maxSolutions {
					return
				}
			}
		}
	}
	dfs(0)
	return solutions
}

// segmentMixedPinyin splits a mixed query like "zhoub", "weixinkf", or "zhb"
// into 1+ leading full syllables (or leading zh/ch/sh) followed by 1..3 trailing
// single-letter consonant initials. Requiring prefix-syllables + suffix-initials
// prevents English words like "docker" (d+o+c+ke+r) or "chrome" (ch+r+o+me) from
// expanding into giant multi-class PCRE regexes.
func segmentMixedPinyin(low string) []string {
	n := len(low)
	if n < 3 || n > 20 {
		return nil
	}
	for trailLen := 1; trailLen <= 3 && trailLen < n; trailLen++ {
		prefix := low[:n-trailLen]
		suffix := low[n-trailLen:]
		// Trailing initials must all be valid Hanzi consonant initials (not vowels a/e/i/o/u/v).
		validSuffix := true
		for i := 0; i < len(suffix); i++ {
			c := suffix[i]
			if c < 'a' || c > 'z' || c == 'a' || c == 'e' || c == 'i' || c == 'o' || c == 'u' || c == 'v' || pinyinInitialMap[c-'a'] == "" {
				validSuffix = false
				break
			}
		}
		if !validSuffix {
			continue
		}

		var headPieces []string
		if prefix == "zh" || prefix == "ch" || prefix == "sh" {
			headPieces = []string{prefix}
		} else if segs := segmentFullPinyin(prefix, 1); len(segs) > 0 {
			headPieces = segs[0]
		}
		if len(headPieces) == 0 || len(headPieces)+trailLen > maxPinyinMixedPieces {
			continue
		}
		// Reject English double-vowel false splits like "geek" -> [ge, e] + k,
		// "book" -> [bo, o] + k, "tool" -> [to, o] + l, "feed" -> [fe, e] + d.
		if len(headPieces) >= 2 {
			hasTrailingSoloVowel := false
			for _, hp := range headPieces[1:] {
				if len(hp) == 1 {
					hasTrailingSoloVowel = true
					break
				}
			}
			if hasTrailingSoloVowel {
				continue
			}
		}
		out := make([]string, 0, len(headPieces)+trailLen)
		out = append(out, headPieces...)
		for i := 0; i < len(suffix); i++ {
			out = append(out, suffix[i:i+1])
		}
		return out
	}
	return nil
}

func charsForMixedPiece(piece string) string {
	switch len(piece) {
	case 0:
		return ""
	case 1:
		c := piece[0]
		if c >= 'a' && c <= 'z' {
			return pinyinInitialMap[c-'a']
		}
		return ""
	default:
		if isValidPinyinPiece(piece) {
			return pinyinFuzzySyl[normalizeFuzzyPinyinSyllable(piece)]
		}
		if chars, ok := pinyinConsonant2[piece]; ok {
			return chars
		}
		return ""
	}
}

// ============================================================================
// Sub-millisecond in-memory Hanzi Pinyin Matcher
// ============================================================================

type hanziCharInfo struct {
	pos       int16 // rune index in original filename
	fuzzySyls []string
	initMask  uint32
	cons2Mask uint8
}

// IndexedHanziFile stores a pre-indexed Chinese filename for ultra-fast (<0.2ms)
// in-memory Pinyin matching without running heavy PCRE regexes inside Everything.
type IndexedHanziFile struct {
	Item       FileSearchItem
	NameLower  string
	PathLower  string
	ExtLower   string
	AllInit    uint32 // union of exact initial bits across Hanzi in Name
	AllFInit   uint32 // union of fuzzy initial bits across Hanzi in Name
	HanziChars []hanziCharInfo
}

// PrepareIndexedHanziFile precomputes compact Pinyin metadata for a file whose
// name contains at least one Hanzi character.
func PrepareIndexedHanziFile(item FileSearchItem) (IndexedHanziFile, bool) {
	initPinyinTables()
	var chars []hanziCharInfo
	var allInit, allFInit uint32
	runeIdx := 0
	for _, r := range item.Name {
		if syls, ok := hanziFuzzySyls[r]; ok {
			im := hanziInitMask[r]
			fim := hanziFuzzyIMask[r]
			chars = append(chars, hanziCharInfo{
				pos:       int16(runeIdx),
				fuzzySyls: syls,
				initMask:  im,
				cons2Mask: hanziCons2Mask[r],
			})
			allInit |= im
			allFInit |= fim
		}
		runeIdx++
	}
	if len(chars) == 0 {
		return IndexedHanziFile{}, false
	}
	nameLow := strings.ToLower(item.Name)
	extLow := ""
	if dot := strings.LastIndexByte(nameLow, '.'); dot >= 0 && dot+1 < len(nameLow) {
		extLow = nameLow[dot+1:]
	}
	return IndexedHanziFile{
		Item:       item,
		NameLower:  nameLow,
		PathLower:  strings.ToLower(item.Path),
		ExtLower:   extLow,
		AllInit:    allInit,
		AllFInit:   allFInit,
		HanziChars: chars,
	}, true
}

type pinyinUnitKind uint8

const (
	pinyinUnitFuzzySyl pinyinUnitKind = iota
	pinyinUnitInit1
	pinyinUnitCons2
)

type pinyinUnit struct {
	kind  pinyinUnitKind
	syl   string // normalized fuzzy syllable
	bit   uint32 // 1 << (c-'a')
	cons2 uint8  // hanziCons2*
}

type pinyinBranchSpec struct {
	units      []pinyinUnit
	maxGap     int16
	reqInit    uint32 // required exact init bits (for init1 units)
	reqFInit   uint32 // required fuzzy init bits (for syl/cons2 units)
}

type compiledPinyinClause struct {
	literal  string
	branches []pinyinBranchSpec
}

// CompiledHanziQuery represents a parsed user query ready to run against an
// in-memory slice of IndexedHanziFile entries in microseconds.
type CompiledHanziQuery struct {
	clauses    []compiledPinyinClause
	extFilters []string // from ext:pdf;docx
	hasPinyin  bool
}

type compiledHanziCacheEntry struct {
	q  CompiledHanziQuery
	ok bool
}

var (
	compiledHanziCacheMu sync.RWMutex
	compiledHanziCache   = make(map[string]compiledHanziCacheEntry, 256)
)

// CompileHanziPinyinQuery compiles a raw user query into an in-memory matcher
// whose semantics mirror ExpandEverythingPinyinQuery. Returns (q, true) only
// when at least one token expands to Pinyin branches.
func CompileHanziPinyinQuery(rawQuery string) (CompiledHanziQuery, bool) {
	trimmed := strings.TrimSpace(rawQuery)
	if trimmed == "" {
		return CompiledHanziQuery{}, false
	}
	if len(trimmed) <= 128 {
		compiledHanziCacheMu.RLock()
		if ent, hit := compiledHanziCache[trimmed]; hit {
			compiledHanziCacheMu.RUnlock()
			return ent.q, ent.ok
		}
		compiledHanziCacheMu.RUnlock()
	}
	q, ok := compileHanziPinyinQueryUncached(trimmed)
	if len(trimmed) <= 128 {
		compiledHanziCacheMu.Lock()
		if len(compiledHanziCache) >= 256 {
			clear(compiledHanziCache)
		}
		compiledHanziCache[trimmed] = compiledHanziCacheEntry{q: q, ok: ok}
		compiledHanziCacheMu.Unlock()
	}
	return q, ok
}

func compileHanziPinyinQueryUncached(trimmed string) (CompiledHanziQuery, bool) {
	if strings.ContainsAny(trimmed, `|<>"*?\/`) || strings.Contains(strings.ToLower(trimmed), "regex:") {
		return CompiledHanziQuery{}, false
	}
	initPinyinTables()
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return CompiledHanziQuery{}, false
	}

	var q CompiledHanziQuery
	expandedCount := 0
	for _, tok := range fields {
		low := strings.ToLower(tok)
		if strings.HasPrefix(low, "ext:") {
			rawExts := strings.TrimPrefix(low, "ext:")
			for _, e := range strings.Split(rawExts, ";") {
				e = strings.TrimPrefix(strings.TrimSpace(e), ".")
				if e != "" {
					q.extFilters = append(q.extFilters, e)
				}
			}
			continue
		}
		// Other Everything modifiers (dm:, size:, file:, folder:, !negate) are
		// not evaluated in-memory; bail out so Everything handles them natively.
		if strings.ContainsRune(tok, ':') || strings.HasPrefix(tok, "!") {
			return CompiledHanziQuery{}, false
		}
		if strings.HasPrefix(tok, ".") || (len(fields) > 1 && commonFileExtWords[low]) {
			q.clauses = append(q.clauses, compiledPinyinClause{literal: low})
			continue
		}
		if expandedCount >= maxPinyinExpandedTokens {
			q.clauses = append(q.clauses, compiledPinyinClause{literal: low})
			continue
		}
		if isASCIIWord(tok) {
			specs := buildPinyinBranchSpecs(low, false)
			if len(specs) > 0 {
				q.clauses = append(q.clauses, compiledPinyinClause{literal: low, branches: specs})
				q.hasPinyin = true
				expandedCount++
			} else {
				q.clauses = append(q.clauses, compiledPinyinClause{literal: low})
			}
			continue
		}
		parts := splitMixedToken(tok)
		if len(parts) <= 1 {
			q.clauses = append(q.clauses, compiledPinyinClause{literal: low})
			continue
		}
		hasDotSuffix := false
		for _, p := range parts {
			if strings.HasPrefix(p.text, ".") {
				hasDotSuffix = true
				break
			}
		}
		partExpanded := false
		for _, p := range parts {
			pl := strings.ToLower(p.text)
			if p.expandable && !partExpanded {
				specs := buildPinyinBranchSpecs(pl, hasDotSuffix)
				if len(specs) > 0 {
					q.clauses = append(q.clauses, compiledPinyinClause{literal: pl, branches: specs})
					q.hasPinyin = true
					partExpanded = true
					expandedCount++
					continue
				}
			}
			q.clauses = append(q.clauses, compiledPinyinClause{literal: pl})
		}
		if !partExpanded {
			// Replace split parts with single literal token to match contiguous substring.
			q.clauses = q.clauses[:len(q.clauses)-len(parts)]
			q.clauses = append(q.clauses, compiledPinyinClause{literal: low})
		}
	}
	return q, q.hasPinyin
}

func buildPinyinBranchSpecs(low string, fullOnlyMulti bool) []pinyinBranchSpec {
	n := len(low)
	if n < 2 || n > 20 {
		return nil
	}
	var specs []pinyinBranchSpec

	// 1. Full-syllable segmentations.
	fullSegs := segmentFullPinyin(low, 2)
	for _, seg := range fullSegs {
		if fullOnlyMulti && len(seg) < 2 {
			continue
		}
		if len(seg) == 0 || len(seg) > maxPinyinFullSyllables {
			continue
		}
		units := make([]pinyinUnit, 0, len(seg))
		var reqF uint32
		ok := true
		for _, syl := range seg {
			fz := normalizeFuzzyPinyinSyllable(syl)
			if pinyinFuzzySyl[fz] == "" {
				ok = false
				break
			}
			var bit uint32
			if len(fz) > 0 && fz[0] >= 'a' && fz[0] <= 'z' {
				bit = 1 << (fz[0] - 'a')
			}
			units = append(units, pinyinUnit{kind: pinyinUnitFuzzySyl, syl: fz, bit: bit})
			reqF |= bit
		}
		if ok {
			specs = append(specs, pinyinBranchSpec{units: units, maxGap: 2, reqFInit: reqF})
		}
	}
	if fullOnlyMulti {
		return specs
	}

	// 2. Mixed full-syllable + consonant/initial segmentation.
	if len(fullSegs) == 0 {
		if mixed := segmentMixedPinyin(low); len(mixed) >= 2 && len(mixed) <= maxPinyinMixedPieces {
			units := make([]pinyinUnit, 0, len(mixed))
			var reqI, reqF uint32
			ok := true
			for _, piece := range mixed {
				switch {
				case len(piece) == 1 && piece[0] >= 'a' && piece[0] <= 'z':
					if pinyinInitialMap[piece[0]-'a'] == "" {
						ok = false
						break
					}
					bit := uint32(1) << (piece[0] - 'a')
					units = append(units, pinyinUnit{kind: pinyinUnitInit1, bit: bit})
					reqI |= bit
				case isValidPinyinPiece(piece):
					fz := normalizeFuzzyPinyinSyllable(piece)
					if pinyinFuzzySyl[fz] == "" {
						ok = false
						break
					}
					var bit uint32
					if len(fz) > 0 && fz[0] >= 'a' && fz[0] <= 'z' {
						bit = 1 << (fz[0] - 'a')
					}
					units = append(units, pinyinUnit{kind: pinyinUnitFuzzySyl, syl: fz, bit: bit})
					reqF |= bit
				case piece == "zh":
					units = append(units, pinyinUnit{kind: pinyinUnitCons2, cons2: hanziCons2ZH})
					reqF |= 1 << ('z' - 'a')
				case piece == "ch":
					units = append(units, pinyinUnit{kind: pinyinUnitCons2, cons2: hanziCons2CH})
					reqF |= 1 << ('c' - 'a')
				case piece == "sh":
					units = append(units, pinyinUnit{kind: pinyinUnitCons2, cons2: hanziCons2SH})
					reqF |= 1 << ('s' - 'a')
				default:
					ok = false
				}
				if !ok {
					break
				}
			}
			if ok {
				specs = append(specs, pinyinBranchSpec{units: units, maxGap: 2, reqInit: reqI, reqFInit: reqF})
			}
		}
	}

	// 3. Pure initials.
	allowInitials := n <= maxPinyinInitialLen && (len(fullSegs) == 0 || n <= 3)
	if allowInitials && ((n >= 4 && strings.ContainsAny(low, "eo")) || (n >= 5 && strings.ContainsAny(low, "aeo"))) {
		allowInitials = false
	}
	if allowInitials {
		units := make([]pinyinUnit, 0, n)
		var reqI uint32
		ok := true
		for i := 0; i < n; i++ {
			c := low[i]
			if c < 'a' || c > 'z' || pinyinInitialMap[c-'a'] == "" {
				ok = false
				break
			}
			bit := uint32(1) << (c - 'a')
			units = append(units, pinyinUnit{kind: pinyinUnitInit1, bit: bit})
			reqI |= bit
		}
		if ok {
			gap := int16(2)
			if n >= 4 {
				gap = 1
			}
			specs = append(specs, pinyinBranchSpec{units: units, maxGap: gap, reqInit: reqI})
		}
	}

	return specs
}

// Match reports whether an indexed Hanzi file satisfies every clause in q.
func (q *CompiledHanziQuery) Match(f *IndexedHanziFile) bool {
	if len(q.extFilters) > 0 {
		matchedExt := false
		for _, e := range q.extFilters {
			if f.ExtLower == e {
				matchedExt = true
				break
			}
		}
		if !matchedExt {
			return false
		}
	}
	for i := range q.clauses {
		cl := &q.clauses[i]
		if cl.literal != "" && strings.Contains(f.NameLower, cl.literal) {
			continue
		}
		if len(cl.branches) == 0 {
			return false
		}
		matchedBranch := false
		for j := range cl.branches {
			if matchPinyinBranch(f, &cl.branches[j]) {
				matchedBranch = true
				break
			}
		}
		if !matchedBranch {
			return false
		}
	}
	return true
}

func matchPinyinBranch(f *IndexedHanziFile, br *pinyinBranchSpec) bool {
	if (f.AllInit&br.reqInit) != br.reqInit || (f.AllFInit&br.reqFInit) != br.reqFInit {
		return false
	}
	chars := f.HanziChars
	if len(chars) < len(br.units) {
		return false
	}
	return matchPinyinBranchDFS(chars, br.units, br.maxGap, 0, 0, -1)
}

func matchPinyinBranchDFS(chars []hanziCharInfo, units []pinyinUnit, maxGap int16, ui, startIdx int, prevPos int16) bool {
	nUnits := len(units)
	if ui == nUnits {
		return true
	}
	u := units[ui]
	limit := len(chars) - (nUnits - ui)
	for ci := startIdx; ci <= limit; ci++ {
		hc := &chars[ci]
		if ui > 0 {
			gap := hc.pos - prevPos - 1
			if gap < 0 {
				continue
			}
			if gap > maxGap {
				// Positions are strictly increasing, so no later Hanzi can fit.
				return false
			}
		}
		if hanziMatchesUnit(hc, u) && matchPinyinBranchDFS(chars, units, maxGap, ui+1, ci+1, hc.pos) {
			return true
		}
	}
	return false
}

func hanziMatchesUnit(hc *hanziCharInfo, u pinyinUnit) bool {
	switch u.kind {
	case pinyinUnitInit1:
		return (hc.initMask & u.bit) != 0
	case pinyinUnitCons2:
		return (hc.cons2Mask & u.cons2) != 0
	case pinyinUnitFuzzySyl:
		for _, s := range hc.fuzzySyls {
			if s == u.syl {
				return true
			}
		}
		return false
	default:
		return false
	}
}
