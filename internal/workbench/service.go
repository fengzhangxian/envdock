package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"envdock/internal/middleware"
	"envdock/internal/store"
)

type Platform interface {
	WriteClipboard(context.Context, string) error
	SaveFile(context.Context, string) (string, error)
	OpenFile(context.Context) (string, error)
	CapturePNG(context.Context, string) ([]byte, error)
	SetHotkey(context.Context, string) error
	SetTrayBehavior(bool, bool)
}

type Service struct {
	store        *store.Store
	manager      *middleware.Manager
	platform     Platform
	configMu     sync.RWMutex
	middlewareMu chan struct{}
	settingsMu   sync.Mutex
	snapshotsMu  sync.Mutex
	snapshots    map[string]snapshot
	mcpFailed    atomic.Bool
}

func (s *Service) MarkMCPFailed() { s.mcpFailed.Store(true) }

type snapshot struct{ url, data string }

func New(s *store.Store, m *middleware.Manager, p Platform) *Service {
	return &Service{store: s, manager: m, platform: p, snapshots: make(map[string]snapshot), middlewareMu: make(chan struct{}, 1)}
}

func (s *Service) lockMiddleware(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case s.middlewareMu <- struct{}{}:
		if err := ctx.Err(); err != nil {
			s.unlockMiddleware()
			return err
		}
		return nil
	}
}

func (s *Service) unlockMiddleware() {
	<-s.middlewareMu
}

func (s *Service) Call(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	return s.call(ctx, action, raw, false)
}

func (s *Service) call(ctx context.Context, action string, raw json.RawMessage, ai bool) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if raw != nil && (len(raw) > 1<<20 || !json.Valid(raw) || len(raw) == 0 || raw[0] != '{') {
		return nil, errors.New("请求必须为 JSON 对象")
	}
	switch action {
	case "config.list", "config.get", "config.save", "config.delete", "config.copy", "config.open", "config.batch":
		return s.config(ctx, action, raw, ai)
	case "middleware.list", "middleware.detect", "middleware.save", "middleware.delete", "middleware.control", "scene.list", "scene.save", "scene.delete", "scene.run":
		return s.middleware(ctx, action, raw)
	case "env.list", "env.save", "env.delete":
		return s.environment(action, raw, ai)
	case "favorite.list", "favorite.save", "favorite.delete", "favorite.open", "favorite.capture", "favorite.clearCache":
		return s.favorite(ctx, action, raw)
	case "settings.get":
		return s.Settings(ctx)
	case "settings.save":
		return s.saveSettings(ctx, raw)
	case "mcp.list", "mcp.copy":
		return s.mcpSettings(ctx, action, raw)
	case "audit.list", "audit.clear", "audit.export", "backup.export", "backup.import":
		return s.localData(ctx, action, raw)
	default:
		return nil, fmt.Errorf("没有此操作")
	}
}

func (s *Service) RunRetention(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		cfg, err := s.Settings(ctx)
		if err == nil {
			_ = s.store.Prune(ctx, cfg.AuditRetentionDays, cfg.AuditMaxEntries)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

var done = struct{}{}

type selection struct {
	ID        string   `json:"id"`
	IDs       []string `json:"ids"`
	Query     string   `json:"query"`
	Operation string   `json:"operation"`
}
