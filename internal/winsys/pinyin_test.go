package winsys

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestExpandEverythingPinyinQuery(t *testing.T) {
	cases := []struct {
		name         string
		in           string
		wantUnchange bool
		mustContain  []string
		mustNotHave  []string
	}{
		{
			name:        "full_pinyin_zhoubao",
			in:          "zhoubao",
			mustContain: []string{"<zhoubao|regex:", "周", "报"},
		},
		{
			name:        "ambiguous_fangan_both_splits",
			in:          "fangan",
			mustContain: []string{"<fangan|regex:", "方", "案", "反", "感"},
		},
		{
			name:        "fuzzy_sound_yinta_matches_yingta",
			in:          "yinta",
			mustContain: []string{"<yinta|regex:", "赢", "他"},
		},
		{
			name:        "fuzzy_v_u_luse",
			in:          "luse",
			mustContain: []string{"<luse|regex:", "绿", "色"},
		},
		{
			name:        "polyphone_chongqi",
			in:          "chongqi",
			mustContain: []string{"<chongqi|regex:", "重", "启"},
		},
		{
			name:        "mixed_full_and_initial_zhoub",
			in:          "zhoub",
			mustContain: []string{"<zhoub|regex:", "周", "报"},
		},
		{
			name:        "mixed_consonant_zhb",
			in:          "zhb",
			mustContain: []string{"<zhb|regex:", "周", "报"},
		},
		{
			name:        "initials_zb",
			in:          "zb",
			mustContain: []string{"<zb|regex:", "周", "报"},
		},
		{
			name:        "initials_wxkfgj",
			in:          "wxkfgj",
			mustContain: []string{"<wxkfgj|regex:", "微", "信", "开", "发", "工", "具"},
		},
		{
			name:        "multi_token_keeps_extension_literal",
			in:          "zb docx",
			mustContain: []string{"<zb|regex:", " docx"},
			mustNotHave: []string{"<docx|regex:"},
		},
		{
			name:        "dotted_filename_zhoubao_docx",
			in:          "zhoubao.docx",
			mustContain: []string{"<zhoubao|regex:", " .docx"},
		},
		{
			name:        "mixed_alnum_zb2026",
			in:          "zb2026",
			mustContain: []string{"<zb|regex:", " 2026"},
		},
		{
			name:        "modifier_ext_preserved",
			in:          "ext:pdf zhoubao",
			mustContain: []string{"ext:pdf <zhoubao|regex:"},
		},
		{
			name:         "single_letter_unchanged",
			in:           "a",
			wantUnchange: true,
		},
		{
			name:         "pure_chinese_unchanged",
			in:           "周报",
			wantUnchange: true,
		},
		{
			name:         "advanced_regex_unchanged",
			in:           "regex:^foo.*bar$",
			wantUnchange: true,
		},
		{
			name:         "quoted_phrase_unchanged",
			in:           `"my file"`,
			wantUnchange: true,
		},
		{
			name:         "hyphenated_identifier_unchanged",
			in:           "app-config",
			wantUnchange: true,
		},
		{
			name:         "english_words_do_not_blow_up_to_6_initials",
			in:           "docker",
			wantUnchange: true,
		},
		{
			name:         "english_chrome_unchanged",
			in:           "chrome",
			wantUnchange: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExpandEverythingPinyinQuery(tc.in)
			if tc.wantUnchange {
				if got != tc.in {
					t.Fatalf("got %q; want unchanged %q", got, tc.in)
				}
				return
			}
			if got == tc.in {
				t.Fatalf("expected %q to expand, got unchanged", tc.in)
			}
			for _, sub := range tc.mustContain {
				if !strings.Contains(got, sub) {
					t.Errorf("expanded(%q) missing %q (len=%d)", tc.in, sub, len(got))
				}
			}
			for _, bad := range tc.mustNotHave {
				if strings.Contains(got, bad) {
					t.Errorf("expanded(%q) unexpectedly contained %q", tc.in, bad)
				}
			}
			// Every regex: segment must never contain an ungrouped '|' inside its pattern.
			if strings.Contains(got, "regex:(") && strings.Contains(got, "|") {
				t.Errorf("unexpected '|' inside parenthesized regex: %q", got)
			}
		})
	}
}

func TestEverythingLivePinyinQueryIfRunning(t *testing.T) {
	st := DetectEverything("")
	if !st.Available {
		t.Skip("Everything not running on test machine")
	}
	for _, q := range []string{"zhoubao", "zb", "zhoub", "zb docx"} {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		t0 := time.Now()
		res, err := QueryEverything(ctx, q, 0, 10, "")
		elapsed := time.Since(t0)
		cancel()
		if err != nil {
			t.Fatalf("QueryEverything(%q) failed after %v: %v", q, elapsed, err)
		}
		if !res.Available {
			t.Fatalf("QueryEverything(%q) reported unavailable", q)
		}
		t.Logf("live Everything %q -> total=%d items=%d in %v", q, res.Total, len(res.Items), elapsed.Round(time.Millisecond))
	}
}
