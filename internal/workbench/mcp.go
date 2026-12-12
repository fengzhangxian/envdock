package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"envdock/internal/mcpbridge"
	"envdock/internal/store"
)

func sliceLen(v any) int {
	if v == nil {
		return -1
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice {
		return rv.Len()
	}
	return -1
}

type operation struct {
	action, description string
	required            []string
	fields              map[string]any
}

func stringField() map[string]any { return map[string]any{"type": "string"} }
func stringsField() map[string]any {
	return map[string]any{"type": "array", "minItems": 1, "maxItems": 200, "items": stringField()}
}
func choice(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
func configFieldsField() map[string]any {
	return map[string]any{
		"type": "array", "maxItems": maxConfigFields,
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":   stringField(),
				"value":  stringField(),
				"secret": map[string]any{"type": "boolean"},
			},
			"required": []string{"name"},
		},
	}
}

var operations = []operation{
	{"middleware.list", "查询本机已登记实例、运行状态、监听端口及探活结果", nil, nil},
	{"middleware.detect", "扫描本机已安装的原生中间件，不自动登记", nil, nil},
	{"middleware.control", "启停已在桌面登记的中间件；按实例返回结果", []string{"ids", "operation"}, map[string]any{"ids": stringsField(), "operation": choice("start", "stop")}},
	{"middleware.delete", "从桌面登记中移除中间件条目，不卸载程序、不停止服务；移除后可重新检测登记", []string{"ids"}, map[string]any{"ids": stringsField()}},
	{"scene.list", "列出已登记的中间件场景", nil, nil},
	{"scene.run", "启停现有场景中登记的实例", []string{"id", "operation"}, map[string]any{"id": stringField(), "operation": choice("start", "stop")}},
	{"config.list", "模糊查找 AI 可访问的环境配置，列表不包含密码；一次最多返回 200 条，truncated 为 true 时请缩小查询范围", nil, map[string]any{"query": stringField()}},
	{"config.get", "按 ID 获取 AI 可访问配置的详情、原始凭据和自定义字段；不得将凭据写入日志或答复", []string{"id"}, map[string]any{"id": stringField()}},
	{"config.save", "新增或更新 AI 可访问配置；fields 为自定义字段，secret 为真的值加密保存；更新时省略 password 则保留，空字符串清除", []string{"name", "type", "environment", "address"}, map[string]any{"id": stringField(), "name": stringField(), "type": stringField(), "environment": stringField(), "address": stringField(), "username": stringField(), "password": stringField(), "note": stringField(), "fields": configFieldsField()}},
	{"config.delete", "批量删除 AI 可访问配置", []string{"ids"}, map[string]any{"ids": stringsField()}},
	{"config.batch", "批量修改 AI 可访问配置的环境名", []string{"ids", "environment"}, map[string]any{"ids": stringsField(), "environment": stringField()}},
	{"env.list", "按名称模糊查找 Windows 环境变量；系统级值默认脱敏，读取原值需指定完整名称和 includeValues", nil, map[string]any{"scope": choice("user", "system"), "query": stringField(), "includeValues": map[string]any{"type": "boolean"}}},
	{"env.save", "新增或更新当前用户的 Windows 环境变量", []string{"name", "value"}, map[string]any{"scope": choice("user"), "name": stringField(), "value": stringField()}},
	{"env.delete", "批量删除当前用户的 Windows 环境变量", []string{"names"}, map[string]any{"scope": choice("user"), "names": stringsField()}},
}

func toolName(action string) string { return strings.ReplaceAll(action, ".", "_") }

func (s *Service) Tools() []mcpbridge.Tool {
	out := make([]mcpbridge.Tool, 0, len(operations))
	for _, o := range operations {
		f := o.fields
		if f == nil {
			f = map[string]any{}
		}
		schema := map[string]any{"type": "object", "properties": f, "additionalProperties": false}
		if len(o.required) > 0 {
			schema["required"] = o.required
		}
		tool := mcpbridge.Tool{Name: toolName(o.action), Description: o.description, InputSchema: schema}
		if o.action == "middleware.control" || o.action == "scene.run" {
			tool.Timeout = 2 * time.Minute
		}
		out = append(out, tool)
	}
	return out
}

func safeAuditReason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "操作超时"
	}
	if errors.Is(err, context.Canceled) {
		return "操作已取消"
	}
	if errors.Is(err, store.ErrNotFound) {
		return "目标条目不存在"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "已禁止 AI") || strings.Contains(msg, "未授权"):
		return "未授权 AI 访问"
	case strings.Contains(msg, "系统") && (strings.Contains(msg, "禁止") || strings.Contains(msg, "只读") || strings.Contains(msg, "不允许")):
		return "系统环境变量禁止 AI 修改"
	case strings.Contains(msg, "不存在") || strings.Contains(msg, "未找到"):
		return "目标条目不存在"
	case strings.Contains(msg, "重复") || strings.Contains(msg, "冲突"):
		return "记录存在冲突"
	case strings.Contains(msg, "无效") || strings.Contains(msg, "缺失") || strings.Contains(msg, "超过") || strings.Contains(msg, "格式") || strings.Contains(msg, "不能为空"):
		return "参数校验失败"
	case strings.Contains(msg, "未开放") || strings.Contains(msg, "没有此操作"):
		return "工具或操作未开放"
	default:
		return "执行失败"
	}
}

func (s *Service) MCPCall(ctx context.Context, name string, raw json.RawMessage) (any, error) {
	start := time.Now()
	status := "OK"
	var act string
	var val any
	var e error
	for _, o := range operations {
		if toolName(o.action) == name {
			act = o.action
			break
		}
	}
	if act == "" {
		return nil, errors.New("工具未开放")
	}
	val, e = s.call(ctx, act, raw, true)
	if e != nil {
		status = "失败"
	}
	args, _ := decode[map[string]json.RawMessage](raw)
	details := map[string]string{"durationMs": strconv.FormatInt(time.Since(start).Milliseconds(), 10)}
	if caller := mcpbridge.CallerFromContext(ctx); caller.ProcessName != "" || caller.ClientName != "" || caller.ProcessPID != 0 {
		if caller.ProcessName != "" {
			details["callerProcess"] = caller.ProcessName
		}
		if caller.ProcessPID != 0 {
			details["callerPid"] = strconv.FormatUint(uint64(caller.ProcessPID), 10)
		}
		if caller.ParentChain != "" {
			details["callerChain"] = caller.ParentChain
		}
		if caller.ClientName != "" {
			if caller.ClientVersion != "" {
				details["callerClient"] = caller.ClientName + " " + caller.ClientVersion
			} else {
				details["callerClient"] = caller.ClientName
			}
		}
	}
	if reason := safeAuditReason(e); reason != "" {
		details["reason"] = reason
	}
	var target string
	if v := args["id"]; len(v) > 0 {
		var id string
		if json.Unmarshal(v, &id) == nil && isGeneratedID(id) {
			target = id
		}
	}
	for _, field := range []string{"ids", "names", "fields"} {
		if v := args[field]; len(v) > 0 {
			var a []json.RawMessage
			if json.Unmarshal(v, &a) == nil {
				details[field+"Count"] = strconv.Itoa(len(a))
			}
		}
	}
	for _, p := range []struct {
		k       string
		allowed []string
	}{{"operation", []string{"start", "stop"}}, {"scope", []string{"user", "system"}}} {
		var v string
		if json.Unmarshal(args[p.k], &v) == nil {
			for _, a := range p.allowed {
				if a == v {
					details[p.k] = v
					break
				}
			}
		}
	}
	for _, field := range []string{"password", "value"} {
		if _, ok := args[field]; ok {
			details[field] = "[已脱敏]"
		}
	}
	for _, field := range []string{"query", "environment", "type", "name"} {
		if v := args[field]; len(v) > 0 {
			var sVal string
			if json.Unmarshal(v, &sVal) == nil {
				sVal = strings.TrimSpace(sVal)
				if sVal != "" && len(sVal) <= 120 {
					details[field] = sVal
				}
			}
		}
	}
	switch out := val.(type) {
	case Config:
		if target == "" && isGeneratedID(out.ID) {
			target = out.ID
		}
		if out.Name != "" {
			if out.Environment != "" {
				details["summary"] = fmt.Sprintf("%s（%s）", out.Name, out.Environment)
			} else {
				details["summary"] = out.Name
			}
		} else {
			details["summary"] = "环境配置条目"
		}
	case map[string]any:
		if results, ok := out["results"].([]outcome); ok {
			n := 0
			for _, r := range results {
				if !r.OK {
					n++
				}
			}
			details["resultCount"] = strconv.Itoa(len(results))
			details["failedCount"] = strconv.Itoa(n)
			if n > 0 {
				status = "部分失败"
			}
		} else if itemsVal, ok := out["items"]; ok {
			if count := sliceLen(itemsVal); count >= 0 {
				details["resultCount"] = strconv.Itoa(count)
			}
		}
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.store.Audit(auditCtx, store.Entry{Time: start.UTC(), Action: name, Kind: "mcp", TargetID: target, Result: status, Details: details}); err != nil {
		if e == nil {
			return nil, errors.New("操作已执行，但审计记录写入失败；请检查数据库状态后再决定是否重试")
		}
		return nil, errors.New("操作失败，且审计记录写入失败")
	}
	return val, e
}

func isGeneratedID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

type mcpServerEntry struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
}

type mcpConfigDoc struct {
	MCPServers map[string]mcpServerEntry `json:"mcpServers"`
}

func mcpStdioConfigJSON() (string, error) {
	command, err := os.Executable()
	if err != nil {
		return "", err
	}
	entry := mcpServerEntry{
		Command: command,
		Args:    []string{"mcp"},
	}
	if dir := os.Getenv("ENVDOCK_DATA_DIR"); dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		entry.Env = map[string]string{"ENVDOCK_DATA_DIR": abs}
	}
	b, err := json.MarshalIndent(mcpConfigDoc{MCPServers: map[string]mcpServerEntry{"envdock": entry}}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (s *Service) mcpSettings(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	if s.mcpFailed.Load() {
		return nil, errors.New("MCP 后台服务未能启动，请退出工作台后重新打开")
	}
	if action == "mcp.list" {
		snippet, _ := mcpStdioConfigJSON()
		return wrapItems([]map[string]string{{
			"id":          "stdio",
			"name":        "本地 stdio",
			"description": "工作台在托盘运行时可用；仅配置给受信任的本地 AI 客户端。",
			"snippet":     snippet,
		}}), nil
	}
	p, e := decode[selection](raw)
	if e != nil {
		return nil, e
	}
	if p.ID != "stdio" {
		return nil, errors.New("请选择 MCP 配置类型")
	}
	snippet, e := mcpStdioConfigJSON()
	if e != nil {
		return nil, e
	}
	return done, s.platform.WriteClipboard(ctx, snippet)
}
