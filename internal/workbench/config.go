package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"envdock/internal/store"
)

const (
	configSecretMarker  = 1
	maxConfigFields     = 32
	maxConfigFieldName  = 100
	maxConfigFieldValue = 16384
	maxConfigSecretSize = 1 << 20
	// AI 列表一次最多返回的条目数和编码后大小，避免超过 MCP 单帧上限
	// 导致整次查询失败；达到上限时返回 truncated 供调用方缩小范围。
	maxAIListItems = 200
	maxAIListBytes = 700 << 10
)

// configSecret is the DPAPI-protected part of a config record. Older records
// stored the password as the whole blob, which decodeConfigSecret still reads.
type configSecret struct {
	Marker   int               `json:"envdockSecret"`
	Password string            `json:"password,omitempty"`
	Fields   map[string]string `json:"fields,omitempty"`
}

func decodeConfigSecret(blob string) configSecret {
	if blob == "" {
		return configSecret{Marker: configSecretMarker}
	}
	var secret configSecret
	if json.Unmarshal([]byte(blob), &secret) == nil && secret.Marker == configSecretMarker {
		return secret
	}
	return configSecret{Marker: configSecretMarker, Password: blob}
}

func encodeConfigSecret(secret configSecret) (string, error) {
	secret.Marker = configSecretMarker
	b, err := json.Marshal(secret)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// fitConfigCopyName keeps a duplicated name inside the 200-byte save limit,
// trimming the original name instead of the suffix.
func fitConfigCopyName(name, suffix string) string {
	limit := 200 - len(suffix)
	for len(name) > limit {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name + suffix
}

func validateConfigFields(fields []ConfigField) error {
	if len(fields) > maxConfigFields {
		return errors.New("自定义字段过多")
	}
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		name := strings.TrimSpace(field.Name)
		if !validateText(name, maxConfigFieldName, true) {
			return errors.New("自定义字段名称为空或过长")
		}
		key := strings.ToLower(name)
		if seen[key] {
			return fmt.Errorf("自定义字段重复：%s", name)
		}
		seen[key] = true
		if !validateText(field.Value, maxConfigFieldValue, false) {
			return errors.New("自定义字段值过长或包含无效字符")
		}
	}
	return nil
}

// addressHasCredentials reports userinfo with a password in an address. A
// scheme-less "user:pass@host" parses as a scheme with opaque data, so the
// same value is retried with a leading "//" before deciding.
func addressHasCredentials(raw string) bool {
	for _, candidate := range []string{raw, "//" + raw} {
		u, err := url.Parse(candidate)
		if err != nil || u.User == nil {
			continue
		}
		if _, hasPassword := u.User.Password(); hasPassword {
			return true
		}
	}
	return false
}

func configMatches(q string, v Config) bool {
	values := []string{v.Name, v.Type, v.Environment, v.Address, v.Note}
	for _, field := range v.Fields {
		if !field.Secret {
			values = append(values, field.Name, field.Value)
		}
	}
	return match(q, values...)
}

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
		out := make([]Config, 0, len(all))
		for _, v := range all {
			if (!ai || !v.AIBlocked) && configMatches(p.Query, v) {
				out = append(out, v)
			}
		}
		if ai {
			total := len(out)
			if len(out) > maxAIListItems {
				out = out[:maxAIListItems]
			}
			cut, used := len(out), 0
			for i, v := range out {
				encoded, err := json.Marshal(v)
				if err != nil {
					continue
				}
				if used+len(encoded) > maxAIListBytes {
					cut = i
					break
				}
				used += len(encoded)
			}
			if cut < len(out) || total > maxAIListItems {
				return map[string]any{"items": out[:cut], "truncated": true, "total": total}, nil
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
				payload := decodeConfigSecret(secret)
				password := payload.Password
				v.Password = &password
				for i := range v.Fields {
					if v.Fields[i].Secret {
						v.Fields[i].Value = payload.Fields[v.Fields[i].Name]
					}
				}
			}
			return v, nil
		}
		if action == "config.open" {
			if !strings.EqualFold(v.Type, "web") {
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
		if v.Fields != nil {
			if e = validateConfigFields(v.Fields); e != nil {
				return nil, e
			}
		}
		if strings.EqualFold(v.Type, "web") {
			if e = validURL(v.Address); e != nil {
				return nil, e
			}
		}
		if addressHasCredentials(v.Address) {
			return nil, errors.New("地址中的认证信息请填写到独立字段")
		}
		oldSecret := configSecret{Marker: configSecretMarker}
		if v.ID != "" {
			old, e := get[Config](ctx, s.store, "config", v.ID)
			if e != nil {
				return nil, e
			}
			if ai && old.AIBlocked {
				return nil, errors.New("此配置未授权 AI 修改")
			}
			if ai {
				v.AIBlocked = old.AIBlocked
			}
			// 省略 fields 表示保留原有自定义字段；显式传空数组才会清空。
			if v.Fields == nil {
				v.Fields = old.Fields
			}
			if old.HasSecret {
				blob, e := s.store.Reveal(ctx, "config", v.ID)
				if e != nil {
					return nil, e
				}
				oldSecret = decodeConfigSecret(blob)
			}
		} else if ai {
			v.AIBlocked = false
		}
		if v.ID == "" {
			v.ID = newID()
		}
		// A nil password keeps the stored one. Secret field values that are
		// omitted or empty keep their stored value; deleting the field removes it.
		password := oldSecret.Password
		if v.Password != nil {
			if !validateText(*v.Password, maxConfigFieldValue, false) {
				return nil, errors.New("凭据过长或包含无效字符")
			}
			password = *v.Password
		}
		secretFields := make(map[string]string, len(v.Fields))
		for i := range v.Fields {
			field := &v.Fields[i]
			field.Name = strings.TrimSpace(field.Name)
			if !field.Secret {
				continue
			}
			value := field.Value
			if value == "" {
				value = oldSecret.Fields[field.Name]
				if value == "" {
					for name, stored := range oldSecret.Fields {
						if strings.EqualFold(name, field.Name) {
							value = stored
							break
						}
					}
				}
			}
			if value != "" {
				secretFields[field.Name] = value
			}
			field.Value = "" // secret values live only in the encrypted blob
		}
		v.HasSecret = password != "" || len(secretFields) > 0
		v.Password = nil
		secretBlob := ""
		if v.HasSecret {
			secretBlob, e = encodeConfigSecret(configSecret{Marker: configSecretMarker, Password: password, Fields: secretFields})
			if e != nil {
				return nil, e
			}
			if len(secretBlob) > maxConfigSecretSize {
				return nil, errors.New("凭据和敏感字段总量过大")
			}
		}
		rec, e := record("config", v.ID, v)
		if e != nil {
			return nil, e
		}
		rec.Secret = secretBlob
		if e = s.store.Put(ctx, rec); e != nil {
			return nil, e
		}
		return v, nil
	case "config.duplicate":
		if ai {
			return nil, errors.New("未知配置操作")
		}
		s.configMu.Lock()
		defer s.configMu.Unlock()
		p, e := decode[selection](raw)
		if e != nil {
			return nil, e
		}
		v, e := get[Config](ctx, s.store, "config", p.ID)
		if e != nil {
			return nil, e
		}
		blob, e := s.store.Reveal(ctx, "config", v.ID)
		if e != nil {
			return nil, e
		}
		oldSecret := decodeConfigSecret(blob)
		secret := configSecret{Password: oldSecret.Password, Fields: make(map[string]string)}
		for i := range v.Fields {
			field := &v.Fields[i]
			if field.Secret {
				value := oldSecret.Fields[field.Name]
				if value == "" {
					for storedName, stored := range oldSecret.Fields {
						if strings.EqualFold(storedName, field.Name) {
							value = stored
							break
						}
					}
				}
				if value != "" {
					secret.Fields[field.Name] = value
				}
				field.Value = ""
			}
		}
		v.Password = nil
		v.HasSecret = secret.Password != "" || len(secret.Fields) > 0
		secretBlob := ""
		if v.HasSecret {
			secretBlob, e = encodeConfigSecret(secret)
			if e != nil {
				return nil, e
			}
		}

		all, e := list[Config](ctx, s.store, "config")
		if e != nil {
			return nil, e
		}
		names := make(map[string]bool, len(all))
		for _, config := range all {
			names[config.Name] = true
		}
		base := strings.TrimSpace(v.Name)
		v.Name = fitConfigCopyName(base, " 副本")
		for n := 2; names[v.Name]; n++ {
			v.Name = fitConfigCopyName(base, fmt.Sprintf(" 副本 %d", n))
		}
		v.ID = newID()
		rec, e := record("config", v.ID, v)
		if e != nil {
			return nil, e
		}
		rec.Secret = secretBlob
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
