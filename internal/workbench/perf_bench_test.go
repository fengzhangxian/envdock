package workbench

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"envdock/internal/middleware"
	"envdock/internal/store"
	"envdock/internal/winsys"
)

func setupBench(b *testing.B) *Service {
	b.Helper()
	db, err := store.Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	return New(db, middleware.New(), new(fakePlatform))
}

func BenchmarkQuickSnapshotAndSearchHotPaths(b *testing.B) {
	s := setupBench(b)
	ctx := context.Background()
	for i := 0; i < 60; i++ {
		mustBench(b, s, "config.save", map[string]any{
			"name": fmt.Sprintf("服务配置-%d", i), "type": "mysql", "environment": "测试",
			"address": fmt.Sprintf("10.0.0.%d:3306", i+1), "username": "dev", "password": "secret",
		})
	}
	for i := 0; i < 40; i++ {
		mustBench(b, s, "favorite.save", map[string]any{
			"name": fmt.Sprintf("研发平台-%d", i), "url": fmt.Sprintf("https://dev%d.example.com", i), "group": "研发",
		})
	}
	for i := 0; i < 80; i++ {
		s.recordQuickUse(fmt.Sprintf("file:C:\\Users\\Admin\\Documents\\doc_%d.md", i), "doc")
	}

	b.Run("storedSettingsFallback", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = s.storedSettingsFallback(ctx)
		}
	})
	b.Run("loadQuickUsage", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = s.loadQuickUsage()
		}
	})
	b.Run("quickSnapshot", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, err := s.quickSnapshot(ctx)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("quickSnapshotUnchanged", func(b *testing.B) {
		initial, err := s.quickSnapshot(ctx)
		if err != nil {
			b.Fatal(err)
		}
		initialMap := initial.(map[string]any)
		epoch, _ := initialMap["snapshotEpoch"].(uint64)
		rawEpoch, _ := json.Marshal(map[string]any{"sinceEpoch": epoch})
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res, err := s.quickSnapshotRequest(ctx, rawEpoch)
			if err != nil {
				b.Fatal(err)
			}
			if res.(map[string]any)["unchanged"] != true {
				b.Fatalf("expected unchanged=true for epoch %d, got %+v", epoch, res)
			}
		}
	})
	b.Run("rankFiles100", func(b *testing.B) {
		items := make([]winsys.FileSearchItem, 100)
		now := time.Now().Unix()
		for i := range items {
			items[i] = winsys.FileSearchItem{
				Name:       fmt.Sprintf("cloud_service_design_doc_%d.md", i),
				Dir:        `D:\work\projects\cloud\docs`,
				Path:       filepath.Join(`D:\work\projects\cloud\docs`, fmt.Sprintf("cloud_service_design_doc_%d.md", i)),
				Size:       4096,
				ModifiedAt: now - int64(i*600),
			}
		}
		rules := winsys.FileSearchRules{
			PriorityDirs: []string{`D:\work\projects`},
			ExcludeNoise: true,
			Usage: map[string]winsys.FileUsageStat{
				`d:\work\projects\cloud\docs\cloud_service_design_doc_42.md`: {Count: 15, LastUsed: now - 30, Queries: map[string]int{"clouddoc": 8}},
			},
		}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = winsys.RankFileSearchItems(items, "clouddoc", rules)
		}
	})
	b.Run("configList60", func(b *testing.B) {
		raw := json.RawMessage(`{"query":""}`)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := s.Call(ctx, "config.list", raw); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("favoriteList40", func(b *testing.B) {
		raw := json.RawMessage(`{"query":""}`)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := s.Call(ctx, "favorite.list", raw); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("recordQuickUseAsync", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = s.recordQuickUse("config:bench-1", "mysql")
		}
	})
	b.Run("compileHanziPinyinCached", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, _ = winsys.CompileHanziPinyinQuery("zhoubao docx")
		}
	})
}

func mustBench(b *testing.B, s *Service, action string, payload any) {
	b.Helper()
	raw, _ := json.Marshal(payload)
	if _, err := s.Call(context.Background(), action, raw); err != nil {
		b.Fatalf("%s: %v", action, err)
	}
}
