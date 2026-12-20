package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"envdock/internal/middleware"
	"envdock/internal/store"
	"envdock/internal/winsys"
)

type Platform interface {
	WriteClipboard(context.Context, string) error
	SaveFile(context.Context, string) (string, error)
	OpenFile(context.Context) (string, error)
	OpenFileWithFilters(ctx context.Context, title, filterName string, extensions []string) (string, error)
	PickFolder(ctx context.Context, title string) (string, error)
	SetHotkey(context.Context, string) error
	SetQuickSearchHotkey(context.Context, string) error
	SetHotkeys(ctx context.Context, mainHotkey, quickHotkey, quickHotkey2 string) error
	SetHotkeyRecording(bool)
	QuickSearchHotkeyError() string
	SetTrayBehavior(bool, bool)
	SetWindowTheme(theme string)
	SetShellAssistantOptions(quickSwitchEnabled, explorerTypeEnabled bool)
	LastExplorerHWND() uintptr
	ActiveDialogInfo() (winsys.FileDialogInfo, bool)
	HideQuickSearch(gen uint64)
	ResizeQuickSearch(width, height int, seq, gen uint64) bool
	ExpandDialogDock(width, height int, gen uint64) (int, bool)
	CollapseDialogDock(gen uint64) bool
	RestoreDialogDockAfterNavigate(dlgHwnd uintptr)
	OpenMainWindow(page, query, scope string)
	NotifyQuickSearchSettingsChanged()
	NotifyUpdateAvailable(version string)
	NotifyFavoritesSynced(added int)
	QuitApp()
	MarkQuickDragPending()
	BeginQuickDrag()
	EndQuickDrag(dropped bool)
}

type middlewareManager interface {
	Detect(context.Context) ([]middleware.Instance, error)
	Register(context.Context, middleware.Instance) (middleware.Instance, error)
	Update(context.Context, middleware.Instance) (middleware.Instance, error)
	Unregister(context.Context, string) error
	ProbeBatch(context.Context, []middleware.Instance) []middleware.BatchResult
	Control(context.Context, middleware.Instance, string) (middleware.Status, error)
}

const middlewareControlConcurrency = 8

type Service struct {
	store                  *store.Store
	manager                middlewareManager
	platform               Platform
	configMu               sync.RWMutex
	middlewareMu           chan struct{}
	middlewareEntriesMu    sync.Mutex
	busyMiddlewareEntries  map[string]chan struct{}
	middlewareControlSlots chan struct{}
	settingsMu             sync.Mutex
	settingsCache          atomic.Pointer[cachedSettingsEntry]
	usageMu                sync.Mutex
	usageLoaded            bool
	usage                  map[string]UsageStat
	usageSnap              atomic.Pointer[quickUsageSnapshot]
	usageFlushTimer        *time.Timer
	envCacheMu             sync.Mutex
	envCacheAt             time.Time
	envUserCache           []winsys.Variable
	envSystemCache         []winsys.Variable
	snapshotCacheMu        sync.Mutex
	snapshotStoreSeq       uint64
	snapshotConfigs        []Config
	snapshotFavorites      []Favorite
	snapshotMiddlewares    []middlewareRow
	snapshotScenes         []Scene
	snapshotEpoch          atomic.Uint64
	evStatusMu             sync.Mutex
	evStatusAt             time.Time
	evStatusInst           string
	evStatusCache          winsys.EverythingStatus
	fileSearchMu           sync.Mutex
	fileSearchGen          uint64
	fileSearchCancel       context.CancelFunc
	mwListCacheMu          sync.Mutex
	mwListCacheAt          time.Time
	mwListCacheSeq         uint64
	mwListCacheVal         any
	mwListFlight           *mwListInflight
	autostartMu            sync.Mutex
	autostartAt            time.Time
	autostartVal           bool
	syncMu                 sync.Mutex
	syncStateMu            sync.Mutex
	syncStateLoaded        bool
	syncState              favoriteSyncDiskState
	syncStatus             FavoriteSyncStatus
	syncWake               chan struct{}
	syncWatchDebounce      time.Duration // optional test override; 0 uses default 1.5s
	faviconMu              sync.Mutex
	browserFaviconBuildMu  sync.Mutex
	faviconEpoch           atomic.Uint64
	faviconMiss            map[string]time.Time
	faviconMem             map[string]string
	faviconMemEpoch        uint64
	browserFaviconAt       time.Time
	browserFaviconByURL    map[string][]byte
	browserFaviconByOrigin map[string][]byte
	appsMu                 sync.RWMutex
	appsLoaded             bool
	appsRefreshing         bool
	appsRefreshDone        chan struct{}
	appsLoadedAt           time.Time
	apps                   []winsys.InstalledApp
	appsByID               map[string]winsys.InstalledApp
	appIconMu              sync.Mutex
	appIconMiss            map[string]time.Time
	previewMu              sync.Mutex
	previewCache           map[string]cachedFilePreview
	appIconMem             map[string]string
	updateMu               sync.Mutex
	updateState            UpdateState
	updateCancel           context.CancelFunc
	updateWake             chan struct{}
	updateAPIBase          string // test hook; empty uses GitHubLatestAPIURL
	updateTempDir          string // test hook; empty uses %TEMP%\EnvDock-Updates
	updateLauncher         func(exePath string, args []string) error
	webdavSyncMu           sync.Mutex
	webdavStateMu          sync.Mutex
	webdavStateLoaded      bool
	webdavState            webdavSyncDiskState
	webdavRunning          atomic.Bool
	webdavWake             chan struct{}
	webdavDirtyMask        atomic.Uint32
	webdavLastSyncedSeq    atomic.Uint64
	webdavChangeDebounce   time.Duration // optional test override; 0 uses default 5s
	webdavStartupDelay     time.Duration // optional test override; 0 uses default 3s
	webdavHTTPClient       *http.Client  // optional test override
	mcpFailed              atomic.Bool
}

func (s *Service) MarkMCPFailed() { s.mcpFailed.Store(true) }

func New(s *store.Store, m middlewareManager, p Platform) *Service {
	return &Service{
		store: s, manager: m, platform: p,
		middlewareMu: make(chan struct{}, 1), busyMiddlewareEntries: make(map[string]chan struct{}),
		middlewareControlSlots: make(chan struct{}, middlewareControlConcurrency),
		syncWake:               make(chan struct{}, 1),
		updateWake:             make(chan struct{}, 1),
		webdavWake:             make(chan struct{}, 1),
	}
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

func (s *Service) call(ctx context.Context, action string, raw json.RawMessage, ai bool) (value any, err error) {
	seqBefore := s.store.WriteSeq()
	// 单个操作出现未预期异常时返回错误，不让整个工作台退出。
	defer func() {
		if recover() != nil {
			value, err = nil, errors.New("操作未完成：内部异常，请重试或重启工作台")
			return
		}
		if err == nil && s.store.WriteSeq() != seqBefore && !strings.HasPrefix(action, "webdav.") {
			if scope := webdavScopeForAction(action); scope != "" {
				s.wakeWebDAVSyncFor(scope)
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	maxBody := 1 << 20
	if action == "favorite.importCommit" {
		maxBody = 8 << 20
	}
	if raw != nil {
		if len(raw) > maxBody {
			if action == "favorite.importCommit" {
				return nil, errors.New("导入数据体积过大，请分批导入")
			}
			return nil, errors.New("请求体超过允许大小")
		}
		if !json.Valid(raw) || len(raw) == 0 || raw[0] != '{' {
			return nil, errors.New("请求必须为 JSON 对象")
		}
	}
	switch action {
	case "config.list", "config.get", "config.save", "config.delete", "config.copy", "config.open", "config.batch", "config.duplicate":
		return s.config(ctx, action, raw, ai)
	case "config.favicons":
		return s.configFavicons(ctx, raw)
	case "middleware.list", "middleware.detect", "middleware.save", "middleware.delete", "middleware.control", "scene.list", "scene.save", "scene.delete", "scene.run":
		return s.middleware(ctx, action, raw)
	case "env.list", "env.save", "env.delete":
		return s.environment(action, raw, ai)
	case "favorite.list", "favorite.save", "favorite.delete", "favorite.open", "favorite.clearCache", "favorite.favicons":
		return s.favorite(ctx, action, raw)
	case "favorite.importSources", "favorite.importParse", "favorite.importCommit":
		return s.favoriteImport(ctx, action, raw)
	case "favorite.syncStatus", "favorite.syncNow", "favorite.syncResetIgnored", "favorite.syncDeduplicate":
		return s.favoriteSyncAction(ctx, action)
	case "quick.snapshot", "quick.middlewareStatus", "quick.favicons", "quick.appIcons", "quick.fileIcons", "quick.filePreview", "quick.searchFiles", "quick.launchApp", "quick.openPath", "quick.revealPath", "quick.startFileDrag", "quick.copyFile", "quick.fileAction", "quick.explorerContext", "quick.quickSwitchContext", "quick.refreshApps", "quick.everythingStatus", "quick.startEverything", "quick.installEverything", "quick.everythingIndexOverview", "quick.syncEverythingFolders", "quick.recordUse", "quick.resetUse", "quick.excludeDir", "quick.openURL", "quick.copy", "quick.hide", "quick.resize", "quick.expandDialogDock", "quick.collapseDialogDock", "quick.openMain":
		return s.quickSearch(ctx, action, raw)
	case "settings.get":
		return s.Settings(ctx)
	case "settings.pickFolder":
		p, err := decode[struct {
			Title string `json:"title"`
		}](raw)
		if err != nil {
			return nil, err
		}
		path, err := s.platform.PickFolder(ctx, p.Title)
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": path, "cancelled": path == ""}, nil
	case "settings.defaultPriorityDirs":
		dirs := winsys.DefaultPriorityDirs()
		if dirs == nil {
			dirs = []string{}
		}
		return map[string]any{"dirs": dirs}, nil
	case "settings.runtime":
		cfg := s.storedSettingsFallback(ctx)
		var (
			evStatus winsys.EverythingStatus
			evOv     winsys.EverythingIndexOverview
			wg       sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			evStatus = s.cachedEverythingStatus(cfg.EverythingInstance, false)
		}()
		go func() {
			defer wg.Done()
			evOv = winsys.InspectEverythingIndexOverview(cfg.EverythingInstance)
		}()
		wg.Wait()
		return map[string]any{
			"platform":                runtime.GOOS,
			"quickSearchHotkeyError":  s.platform.QuickSearchHotkeyError(),
			"everythingStatus":        evStatus,
			"everythingIndexOverview": evOv,
			"appCount":                s.cachedAppCount(),
		}, nil
	case "settings.hotkeyRecording":
		p, err := decode[struct {
			Active bool `json:"active"`
		}](raw)
		if err != nil {
			return nil, err
		}
		s.platform.SetHotkeyRecording(p.Active)
		return done, nil
	case "settings.previewTheme":
		p, err := decode[struct {
			Theme string `json:"theme"`
		}](raw)
		if err != nil {
			return nil, err
		}
		s.platform.SetWindowTheme(p.Theme)
		return done, nil
	case "settings.save":
		return s.saveSettings(ctx, raw)
	case "update.status", "update.check", "update.download", "update.cancelDownload", "update.install", "update.setAutoCheck", "update.openURL":
		return s.updateAction(ctx, action, raw)
	case "mcp.list", "mcp.copy":
		return s.mcpSettings(ctx, action, raw)
	case "webdav.status", "webdav.save", "webdav.test", "webdav.sync":
		return s.webdavAction(ctx, action, raw)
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
		// 与设置保存共用锁，避免用旧保留策略覆盖刚保存的上限。
		// 使用 readStoredSettings 跳过 schtasks.exe 派生，避免启动和周期任务阻塞。
		s.settingsMu.Lock()
		cfg, err := s.readStoredSettings(ctx)
		if err == nil {
			err = s.store.Prune(ctx, cfg.AuditRetentionDays, cfg.AuditMaxEntries)
		}
		s.settingsMu.Unlock()
		if err != nil {
			fmt.Fprintln(os.Stderr, "EnvDock audit retention:", err)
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
