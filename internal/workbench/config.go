package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"envdock/internal/store"
)

func (s *Service) config(ctx context.Context, action string, raw json.RawMessage, ai bool) (any, error) {
	switch action {
	case "config.list":
		s.configMu.RLock()
		defer s.configMu.RUnlock()
		p, e := decode[selection](raw)
		if e != nil {
			return nil, e
		}
		all, e := list[Config](ctx, s.store, "config")
		if e != nil {
			return nil, e
		}
		out := all[:0]
		for _, v := range all {
			if (!ai || !v.AIBlocked) && match(p.Query, v.Name, v.Type, v.Environment, v.Address, v.Note) {
				out = append(out, v)
			}
		}
		return wrapItems(out), nil
	case "config.get", "config.open", "config.copy":
		s.configMu.RLock()
		defer s.configMu.RUnlock()
		p, e := decode[selection](raw)
		if e != nil {
			return nil, e
		}
		v, e := get[Config](ctx, s.store, "config", p.ID)
		if e != nil {
			return nil, e
		}
		if ai && v.AIBlocked {
			return nil, errors.New("此配置未授权 AI 访问")
		}
		if action == "config.get" {
			if v.HasSecret {
				secret, e := s.store.Reveal(ctx, "config", v.ID)
				if e != nil {
					return nil, e
				}
				v.Password = &secret
			}
			return v, nil
		}
		if action == "config.open" {
			if v.Type != "web" {
				return nil, errors.New("此条目不是 Web 站点")
			}
			return done, openURL(v.Address)
		}
		return done, s.platform.WriteClipboard(ctx, fmt.Sprintf("使用 EnvDock MCP 的 config_get 工具读取已授权的环境配置，参数 ID：%s。不要把凭据写入文件、日志或回复。", v.ID))
	case "config.save":
		s.configMu.Lock()
		defer s.configMu.Unlock()
		v, e := decode[Config](raw)
		if e != nil {
			return nil, e
		}
		v.Name = strings.TrimSpace(v.Name)
		if !validateText(v.Name, 200, true) || !validateText(v.Type, 50, true) || !validateText(v.Environment, 100, true) || !validateText(v.Address, 2048, true) || !validateText(v.Username, 512, false) || !validateText(v.Note, 8192, false) {
			return nil, errors.New("配置字段缺失或超过长度限制")
		}
		if v.Type == "web" {
			if e = validURL(v.Address); e != nil {
				return nil, e
			}
		}
		if u, e := url.Parse(v.Address); e == nil && u.User != nil {
			return nil, errors.New("地址中的认证信息请填写到独立字段")
		}
		v.HasSecret = false
		if v.ID != "" {
			old, e := get[Config](ctx, s.store, "config", v.ID)
			if e != nil {
				return nil, e
			}
			if ai && old.AIBlocked {
				return nil, errors.New("此配置未授权 AI 修改")
			}
			v.HasSecret = old.HasSecret
			if ai {
				v.AIBlocked = old.AIBlocked
			}
		} else if ai {
			v.AIBlocked = false
		}
		if v.ID == "" {
			v.ID = newID()
		}
		secret := v.Password
		v.Password = nil
		if secret != nil {
			if !validateText(*secret, 16384, false) {
				return nil, errors.New("凭据过长或包含无效字符")
			}
			v.HasSecret = *secret != ""
		}
		rec, e := record("config", v.ID, v)
		if e != nil {
			return nil, e
		}
		rec.KeepSecret = secret == nil
		if secret != nil {
			rec.Secret = *secret
		}
		if e = s.store.Put(ctx, rec); e != nil {
			return nil, e
		}
		return v, nil
	case "config.delete", "config.batch":
		s.configMu.Lock()
		defer s.configMu.Unlock()
		p, e := decode[struct {
			IDs         []string `json:"ids"`
			Environment string   `json:"environment"`
		}](raw)
		if e != nil {
			return nil, e
		}
		if e = validIDs(p.IDs); e != nil {
			return nil, e
		}
		current := make([]Config, 0, len(p.IDs))
		for _, id := range p.IDs {
			v, e := get[Config](ctx, s.store, "config", id)
			if e != nil {
				return nil, e
			}
			if ai && v.AIBlocked {
				return nil, errors.New("选中配置包含未授权条目")
			}
			current = append(current, v)
		}
		if action == "config.delete" {
			return done, s.store.Delete(ctx, "config", p.IDs)
		}
		if !validateText(p.Environment, 100, true) {
			return nil, errors.New("请输入环境名称")
		}
		batch := make([]store.Record, 0, len(current))
		for _, v := range current {
			v.Environment = p.Environment
			r, e := record("config", v.ID, v)
			if e != nil {
				return nil, e
			}
			r.KeepSecret = true
			batch = append(batch, r)
		}
		return done, s.store.PutBatch(ctx, batch)
	}
	return nil, errors.New("未知配置操作")
}
