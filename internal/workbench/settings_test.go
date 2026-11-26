package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"envdock/internal/store"
)

func legacySettingsRecord(glass int) map[string]any {
	return map[string]any{
		"theme": "dark", "accent": "teal", "glass": glass, "font": "system",
		"fontSize": 14, "lineHeight": 1.5, "autostart": false, "hotkey": "",
		"minimizeToTray": false, "closeToTray": true,
		"auditRetentionDays": 30, "auditMaxEntries": 10000,
	}
}

func TestCorruptSettingsKeepsRetentionFromDefaults(t *testing.T) {
	s, _ := setup(t)
	raw := json.RawMessage(`{"fontSize":"large"}`)
	if err := s.store.Put(context.Background(), store.Record{Kind: "settings", ID: "desktop", Data: raw}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Settings(context.Background())
	if err != nil || got.Theme != "dark" || got.AuditRetentionDays != 30 {
		t.Fatalf("Settings fallback = %+v, %v", got, err)
	}
	if _, err := s.readSettings(context.Background()); !errors.Is(err, errCorruptSettings) {
		t.Fatalf("readSettings error = %v, want corrupt settings", err)
	}
}

func TestSettingsSaveTheme(t *testing.T) {
	for _, theme := range []string{
		"system", "light", "dark", "midnight", "forest", "violet", "sand",
		"obsidian", "nord", "tokyo", "rosepine", "ember", "ocean",
		"mint", "sakura", "slate", "lavender",
	} {
		t.Run(theme, func(t *testing.T) {
			s, _ := setup(t)
			patch := map[string]any{"patch": map[string]string{"theme": theme}}
			saved := must(t, s, false, "settings.save", patch).(Settings)
			if saved.Theme != theme {
				t.Fatalf("saved theme = %q, want %q", saved.Theme, theme)
			}
			stored, err := get[Settings](context.Background(), s.store, "settings", "desktop")
			if err != nil || stored.Theme != theme {
				t.Fatalf("stored theme = %q, want %q (err: %v)", stored.Theme, theme, err)
			}
		})
	}

	t.Run("unknown", func(t *testing.T) {
		s, _ := setup(t)
		initial := map[string]any{"patch": map[string]string{"theme": "light"}}
		must(t, s, false, "settings.save", initial)

		patch := map[string]any{"patch": map[string]string{"theme": "unknown"}}
		if _, err := invoke(t, s, false, "settings.save", patch); err == nil || err.Error() != "主题无效" {
			t.Fatalf("saving unknown theme returned %v, want theme validation error", err)
		}
		stored, err := get[Settings](context.Background(), s.store, "settings", "desktop")
		if err != nil || stored.Theme != "light" {
			t.Fatalf("stored theme after rejection = %q, want light (err: %v)", stored.Theme, err)
		}
	})
}

func TestSettingsGlassTransparencyCompatibility(t *testing.T) {
	t.Run("legacy record inherits glass", func(t *testing.T) {
		s, _ := setup(t)
		r, err := record("settings", "desktop", legacySettingsRecord(73))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.store.Put(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		got := must(t, s, false, "settings.get", map[string]any{}).(Settings)
		if got.Glass != 73 || got.GlassTransparency != 73 {
			t.Fatalf("legacy settings = glass %d transparency %d, want both 73", got.Glass, got.GlassTransparency)
		}
		// 保存其他单项时，继承的透明度随记录一起持久化。
		saved := must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"fontSize": 16}}).(Settings)
		if saved.Glass != 73 || saved.GlassTransparency != 73 || saved.FontSize != 16 {
			t.Fatalf("saved settings = %+v", saved)
		}
	})

	t.Run("explicit zero survives single item saves", func(t *testing.T) {
		s, _ := setup(t)
		saved := must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"glass": 80, "glassTransparency": 0}}).(Settings)
		if saved.Glass != 80 || saved.GlassTransparency != 0 {
			t.Fatalf("saved settings = glass %d transparency %d, want 80 and 0", saved.Glass, saved.GlassTransparency)
		}
		r, err := s.store.Get(context.Background(), "settings", "desktop")
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(r.Data, &fields); err != nil {
			t.Fatal(err)
		}
		if raw, ok := fields["glassTransparency"]; !ok || string(raw) != "0" {
			t.Fatalf("stored glassTransparency = %s (present %t), want explicit 0", raw, ok)
		}
		saved = must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"theme": "light"}}).(Settings)
		if saved.Glass != 80 || saved.GlassTransparency != 0 || saved.Theme != "light" {
			t.Fatalf("settings after single item save = %+v", saved)
		}
	})

	t.Run("glass and transparency stay independent", func(t *testing.T) {
		s, _ := setup(t)
		must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"glass": 20, "glassTransparency": 65}})
		saved := must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"glass": 90}}).(Settings)
		if saved.Glass != 90 || saved.GlassTransparency != 65 {
			t.Fatalf("changing blur moved transparency: %+v", saved)
		}
		saved = must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"glassTransparency": 5}}).(Settings)
		if saved.Glass != 90 || saved.GlassTransparency != 5 {
			t.Fatalf("changing transparency moved blur: %+v", saved)
		}
	})

	t.Run("old tolerant readers keep existing fields", func(t *testing.T) {
		r, err := record("settings", "desktop", Defaults())
		if err != nil {
			t.Fatal(err)
		}
		var legacy struct {
			Theme string `json:"theme"`
			Glass int    `json:"glass"`
		}
		if err := json.Unmarshal(r.Data, &legacy); err != nil || legacy.Theme != "dark" || legacy.Glass != 36 {
			t.Fatalf("old reader decoded %+v (err: %v)", legacy, err)
		}
	})
}

func TestSettingsGlassTransparencyValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value int
		valid bool
	}{
		{name: "minimum", value: 0, valid: true},
		{name: "maximum", value: 100, valid: true},
		{name: "below minimum", value: -1},
		{name: "above maximum", value: 101},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := setup(t)
			_, err := invoke(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"glassTransparency": tc.value}})
			if (err == nil) != tc.valid {
				t.Fatalf("settings.save(%d) returned %v, want valid = %t", tc.value, err, tc.valid)
			}
			cfg := Defaults()
			cfg.GlassTransparency = tc.value
			r, e := record("settings", "desktop", cfg)
			if e != nil {
				t.Fatal(e)
			}
			if e := validateBackupRecord(r); (e == nil) != tc.valid {
				t.Fatalf("validateBackupRecord(%d) returned %v, want valid = %t", tc.value, e, tc.valid)
			}
		})
	}
}

func TestSettingsTransparencyBackup(t *testing.T) {
	legacy := func(t *testing.T, s *Service, glass int) {
		t.Helper()
		r, err := record("settings", "desktop", legacySettingsRecord(glass))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.store.Put(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		if err := validateBackupRecord(r); err != nil {
			t.Fatalf("legacy settings backup record rejected: %v", err)
		}
	}

	t.Run("legacy backup inherits glass", func(t *testing.T) {
		s, p := setup(t)
		legacy(t, s, 73)
		p.path = filepath.Join(t.TempDir(), "backup.envdock")
		password := map[string]string{"password": "testing-only-backup"}
		must(t, s, false, "backup.export", password)
		restored, p2 := setup(t)
		p2.path = p.path
		must(t, restored, false, "backup.import", password)
		got := must(t, restored, false, "settings.get", map[string]any{}).(Settings)
		if got.Glass != 73 || got.GlassTransparency != 73 {
			t.Fatalf("restored legacy settings = glass %d transparency %d, want both 73", got.Glass, got.GlassTransparency)
		}
	})

	t.Run("explicit zero round trips", func(t *testing.T) {
		s, p := setup(t)
		must(t, s, false, "settings.save", map[string]any{"patch": map[string]any{"glass": 80, "glassTransparency": 0}})
		p.path = filepath.Join(t.TempDir(), "backup.envdock")
		password := map[string]string{"password": "testing-only-backup"}
		must(t, s, false, "backup.export", password)
		restored, p2 := setup(t)
		p2.path = p.path
		must(t, restored, false, "backup.import", password)
		got := must(t, restored, false, "settings.get", map[string]any{}).(Settings)
		if got.Glass != 80 || got.GlassTransparency != 0 {
			t.Fatalf("restored settings = glass %d transparency %d, want 80 and 0", got.Glass, got.GlassTransparency)
		}
	})
}

func TestSettingsBackupThemeAndGlassValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		theme string
		glass int
		valid bool
	}{
		{name: "minimum glass", theme: "midnight", glass: 0, valid: true},
		{name: "maximum glass", theme: "forest", glass: 100, valid: true},
		{name: "violet", theme: "violet", glass: 50, valid: true},
		{name: "sand", theme: "sand", glass: 50, valid: true},
		{name: "below minimum glass", theme: "midnight", glass: -1},
		{name: "above maximum glass", theme: "forest", glass: 101},
		{name: "unknown theme", theme: "unknown", glass: 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Defaults()
			cfg.Theme, cfg.Glass = tc.theme, tc.glass
			r, err := record("settings", "desktop", cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateBackupRecord(r); (err == nil) != tc.valid {
				t.Fatalf("validateBackupRecord returned %v, want valid = %t", err, tc.valid)
			}
		})
	}
}
