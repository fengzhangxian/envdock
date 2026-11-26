package workbench

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"envdock/internal/winsys"
)

func openURL(u string) error {
	if e := validURL(u); e != nil {
		return e
	}
	return winsys.OpenURL(u)
}

func (s *Service) environment(action string, raw json.RawMessage, ai bool) (any, error) {
	p, e := decode[struct {
		Scope         string   `json:"scope"`
		Query         string   `json:"query"`
		Name          string   `json:"name"`
		Value         *string  `json:"value"`
		Names         []string `json:"names"`
		IncludeValues bool     `json:"includeValues"`
	}](raw)
	if e != nil {
		return nil, e
	}
	if p.Scope == "" {
		p.Scope = "user"
	}
	if p.Scope != "user" && p.Scope != "system" {
		return nil, errors.New("请选择有效的环境变量作用域")
	}
	if action == "env.list" {
		v, e := winsys.ListEnv(p.Scope, p.Query)
		if v == nil {
			v = []winsys.Variable{}
		}
		if ai && p.Scope == "system" {
			if p.IncludeValues && strings.TrimSpace(p.Query) == "" {
				return nil, errors.New("读取系统变量原值需要指定变量名称")
			}
			// 脱敏时只允许按名称匹配，避免用原值匹配结果反推受保护的值。
			if !p.IncludeValues && strings.TrimSpace(p.Query) != "" {
				query := strings.ToLower(strings.TrimSpace(p.Query))
				matched := v[:0]
				for _, item := range v {
					if strings.Contains(strings.ToLower(item.Name), query) {
						matched = append(matched, item)
					}
				}
				v = matched
			}
			for i := range v {
				if !p.IncludeValues || !strings.EqualFold(strings.TrimSpace(p.Query), v[i].Name) {
					v[i].Value = "[已脱敏]"
				}
			}
		}
		return wrapItems(v), e
	}
	if ai && p.Scope == "system" {
		return nil, errors.New("系统级环境变量只能在桌面界面修改")
	}
	if action == "env.save" {
		if p.Value == nil {
			return nil, errors.New("缺少 value 参数；如需保存空值，请显式传入空字符串")
		}
		return done, winsys.SetEnv(p.Scope, p.Name, *p.Value, !ai)
	}
	if len(p.Names) == 0 && p.Name != "" {
		p.Names = []string{p.Name}
	}
	if e = validIDs(p.Names); e != nil {
		return nil, e
	}
	// 先校验全部名称，避免批次执行到一半才发现非法名称。
	for _, name := range p.Names {
		if e = winsys.ValidateEnvName(name); e != nil {
			return nil, fmt.Errorf("%s：%w", name, e)
		}
	}
	var failed []string
	for _, name := range p.Names {
		if e = winsys.DeleteEnv(p.Scope, name, !ai); e != nil {
			failed = append(failed, name+"："+e.Error())
		}
	}
	if len(failed) > 0 {
		return nil, fmt.Errorf("部分变量删除失败（已删除 %d/%d）：%s", len(p.Names)-len(failed), len(p.Names), strings.Join(failed, "；"))
	}
	return done, nil
}

func (s *Service) favorite(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	p, e := decode[selection](raw)
	if e != nil {
		return nil, e
	}
	switch action {
	case "favorite.list":
		items, e := list[Favorite](ctx, s.store, "favorite")
		if e != nil {
			return nil, e
		}
		type card struct {
			Favorite
			Thumbnail string `json:"thumbnail,omitempty"`
		}
		out := make([]card, 0, len(items))
		s.snapshotsMu.Lock()
		defer s.snapshotsMu.Unlock()
		for _, v := range items {
			if !match(p.Query, v.Name, v.URL, v.Group, v.Description, strings.Join(v.Tags, " ")) {
				continue
			}
			c := card{Favorite: v}
			if shot := s.snapshots[v.ID]; shot.url == v.URL {
				c.Thumbnail = shot.data
			}
			out = append(out, c)
		}
		return wrapItems(out), nil
	case "favorite.save":
		v, e := decode[Favorite](raw)
		if e != nil {
			return nil, e
		}
		v.Name = strings.TrimSpace(v.Name)
		v.URL = strings.TrimSpace(v.URL)
		if !validateText(v.Name, 200, true) || !validateText(v.URL, 2048, true) || !validateText(v.Description, 8192, false) || !validateText(v.Group, 100, false) || len(v.Tags) > 30 {
			return nil, errors.New("收藏字段缺失或超过长度限制")
		}
		for _, tag := range v.Tags {
			if !validateText(tag, 100, true) {
				return nil, errors.New("收藏标签无效")
			}
		}
		if e = validURL(v.URL); e != nil {
			return nil, e
		}
		v.ID, e = idForSave(ctx, s.store, "favorite", v.ID)
		if e != nil {
			return nil, e
		}
		if e = put(ctx, s.store, "favorite", v.ID, v); e != nil {
			return nil, e
		}
		s.clearFavoriteSyncIgnored([]string{v.URL})
		return v, nil
	case "favorite.delete":
		if e = validIDs(p.IDs); e != nil {
			return nil, e
		}
		var deletedURLs []string
		for _, id := range p.IDs {
			if existing, err := get[Favorite](ctx, s.store, "favorite", id); err == nil {
				deletedURLs = append(deletedURLs, existing.URL)
			}
		}
		if e = s.store.Delete(ctx, "favorite", p.IDs); e != nil {
			return nil, e
		}
		s.markSyncedFavoritesDeleted(deletedURLs)
		s.snapshotsMu.Lock()
		for _, id := range p.IDs {
			delete(s.snapshots, id)
		}
		s.snapshotsMu.Unlock()
		return done, nil
	case "favorite.clearCache":
		s.snapshotsMu.Lock()
		clear(s.snapshots)
		s.snapshotsMu.Unlock()
		return done, nil
	case "favorite.open", "favorite.capture":
		v, e := get[Favorite](ctx, s.store, "favorite", p.ID)
		if e != nil {
			return nil, e
		}
		if e = validURL(v.URL); e != nil {
			return nil, e
		}
		if action == "favorite.open" {
			return done, openURL(v.URL)
		}
		b, e := s.platform.CapturePNG(ctx, v.URL)
		if e != nil {
			return nil, e
		}
		if len(b) == 0 || len(b) > 1<<20 {
			return nil, errors.New("截图为空或超过 1 MB")
		}
		data := "data:image/png;base64," + base64.StdEncoding.EncodeToString(b)
		s.snapshotsMu.Lock()
		if len(s.snapshots) >= 8 {
			for id := range s.snapshots {
				delete(s.snapshots, id)
				break
			}
		}
		s.snapshots[p.ID] = snapshot{v.URL, data}
		s.snapshotsMu.Unlock()
		return map[string]string{"thumbnail": data}, nil
	}
	return nil, errors.New("未知收藏操作")
}
