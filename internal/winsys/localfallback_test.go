package winsys

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestScanLocalScopeFallback(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel string) {
		t.Helper()
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("ok"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("项目周报.docx")
	mustWrite(filepath.Join("docs", "architecture-spec.md"))
	mustWrite(filepath.Join("docs", "会议纪要.txt"))
	mustWrite(filepath.Join("node_modules", "ignored-pkg", "项目周报.js"))

	// 1. Literal match (skips node_modules unless explicitly requested).
	res := ScanLocalScopeFallback(context.Background(), root, "周报", 20, FileSearchRules{ScopeDir: root})
	if len(res.Items) != 1 || res.Items[0].Name != "项目周报.docx" {
		t.Fatalf("expected only root 项目周报.docx (node_modules skipped), got %+v", res.Items)
	}

	// 2. Hanzi Pinyin initials match ("hyjy" -> 会议纪要.txt).
	pyRes := ScanLocalScopeFallback(context.Background(), root, "hyjy", 20, FileSearchRules{ScopeDir: root})
	if len(pyRes.Items) == 0 || pyRes.Items[0].Name != "会议纪要.txt" {
		t.Fatalf("expected Pinyin match for 会议纪要.txt, got %+v", pyRes.Items)
	}

	// 3. English fuzzy subsequence match ("archspec" -> architecture-spec.md).
	fzRes := ScanLocalScopeFallback(context.Background(), root, "archspec", 20, FileSearchRules{ScopeDir: root})
	if len(fzRes.Items) == 0 || fzRes.Items[0].Name != "architecture-spec.md" {
		t.Fatalf("expected English fuzzy match for architecture-spec.md, got %+v", fzRes.Items)
	}

	// 4. Empty query lists entries in scope.
	allRes := ScanLocalScopeFallback(context.Background(), root, "", 20, FileSearchRules{ScopeDir: root})
	if len(allRes.Items) < 4 {
		t.Fatalf("expected >=4 items for empty scoped listing, got %+v", allRes.Items)
	}
}
