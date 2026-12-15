package workbench

import (
	"context"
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
		userVars, sysVars := s.cachedEnvLists()
		src := userVars
		if p.Scope == "system" {
			src = sysVars
		}
		q := strings.ToLower(strings.TrimSpace(p.Query))
		v := make([]winsys.Variable, 0, len(src))
		if ai && p.Scope == "system" {
			if p.IncludeValues && q == "" {
				return nil, errors.New("读取系统变量原值需要指定变量名称")
			}
			for _, item := range src {
				if q != "" {
					if !p.IncludeValues {
						if !strings.Contains(strings.ToLower(item.Name), q) {
							continue
						}
					} else if !strings.Contains(strings.ToLower(item.Name), q) && !strings.Contains(strings.ToLower(item.Value), q) {
						continue
					}
				}
				if !p.IncludeValues || !strings.EqualFold(strings.TrimSpace(p.Query), item.Name) {
					item.Value = "[已脱敏]"
				}
				v = append(v, item)
			}
		} else {
			for _, item := range src {
				if q == "" || strings.Contains(strings.ToLower(item.Name), q) || strings.Contains(strings.ToLower(item.Value), q) {
					v = append(v, item)
				}
			}
		}
		return wrapItems(v), nil
	}
	if ai && p.Scope == "system" {
		return nil, errors.New("系统级环境变量只能在桌面界面修改")
	}
	if action == "env.save" {
		if p.Value == nil {
			return nil, errors.New("缺少 value 参数；如需保存空值，请显式传入空字符串")
		}
		err := winsys.SetEnv(p.Scope, p.Name, *p.Value, !ai)
		if err == nil {
			s.invalidateEnvCache()
		}
		return done, err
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
		if len(failed) < len(p.Names) {
			s.invalidateEnvCache()
		}
		return nil, fmt.Errorf("部分变量删除失败（已删除 %d/%d）：%s", len(p.Names)-len(failed), len(p.Names), strings.Join(failed, "；"))
	}
	s.invalidateEnvCache()
	return done, nil
}

func (s *Service) favorite(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	p, e := decode[selection](raw)
	if e != nil {
		return nil, e
	}
	switch action {
	case "favorite.list":
		_, items, _, _, e := s.cachedStoreRecords(ctx)
		if e != nil {
			return nil, e
		}
		out := make([]Favorite, 0, len(items))
		for _, v := range items {
			if !match(p.Query, v.Name, v.URL, v.Group, v.Description, strings.Join(v.Tags, " ")) {
				continue
			}
			out = append(out, v)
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
		return done, nil
	case "favorite.clearCache":
		s.clearFaviconCache()
		return done, nil
	case "favorite.favicons":
		return s.favoriteFavicons(ctx, raw)
	case "favorite.open":
		v, e := get[Favorite](ctx, s.store, "favorite", p.ID)
		if e != nil {
			return nil, e
		}
		if e = validURL(v.URL); e != nil {
			return nil, e
		}
		return done, openURL(v.URL)
	}
	return nil, errors.New("未知收藏操作")
}
