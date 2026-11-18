package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"envdock/internal/middleware"
)

type middlewareRow struct {
	middleware.Instance
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	Ports  []int  `json:"ports"`
	Health string `json:"health,omitempty"`
}

type outcome struct {
	ID       string `json:"id"`
	OK       bool   `json:"ok"`
	Message  string `json:"message,omitempty"`
	State    string `json:"state,omitempty"`
	Health   string `json:"health,omitempty"`
	Running  bool   `json:"running"`
	NotReady bool   `json:"notReady,omitempty"`
}

func (s *Service) middleware(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	p, e := decode[selection](raw)
	if e != nil {
		return nil, e
	}
	if action == "middleware.detect" {
		found, e := s.manager.Detect(ctx)
		if e != nil && len(found) == 0 {
			return nil, e
		}
		if found == nil {
			found = []middleware.Instance{}
		}
		result := map[string]any{"items": found}
		if e != nil {
			result["warning"] = e.Error()
		}
		return result, nil
	}
	if e = s.lockMiddleware(ctx); e != nil {
		return nil, e
	}
	defer s.unlockMiddleware()
	switch action {
	case "middleware.list":
		entries, e := list[middleware.Instance](ctx, s.store, "middleware")
		if e != nil {
			return nil, e
		}
		rows := make([]middlewareRow, len(entries))
		for i, item := range entries {
			rows[i] = middlewareRow{Instance: item, Status: "unknown", Ports: []int{}}
			if _, e = s.manager.Register(ctx, item); e != nil {
				rows[i].Detail = e.Error()
			}
		}
		for i, r := range s.manager.ProbeBatch(ctx, entries) {
			rows[i].Status = r.Status.State
			rows[i].Health = r.Status.Health
			ports := map[int]bool{}
			for _, l := range r.Status.Listeners {
				if l.Protocol == "tcp" {
					ports[l.Port] = true
				}
			}
			for port := range ports {
				rows[i].Ports = append(rows[i].Ports, port)
			}
			sort.Ints(rows[i].Ports)
			detail := []string{}
			for _, v := range []string{rows[i].Detail, r.Error, r.Status.ListenerError} {
				if v != "" {
					detail = append(detail, v)
				}
			}
			rows[i].Detail = strings.Join(detail, "；")
		}
		return wrapItems(rows), nil
	case "middleware.save":
		v, e := decode[middleware.Instance](raw)
		if e != nil {
			return nil, e
		}
		if !validateText(v.Name, 200, true) || !validateText(v.Kind, 100, true) || !validateText(v.Version, 100, false) {
			return nil, errors.New("实例名称、类型或版本无效")
		}
		if v.ID == "" {
			v.ID = newID()
			v, e = s.manager.Register(ctx, v)
			if e != nil {
				return nil, e
			}
			if e = put(ctx, s.store, "middleware", v.ID, v); e != nil {
				return nil, errors.Join(e, s.manager.Unregister(ctx, v.ID))
			}
			return v, nil
		}
		old, e := get[middleware.Instance](ctx, s.store, "middleware", v.ID)
		if e != nil {
			return nil, e
		}
		updated, e := s.manager.Update(ctx, v)
		newRegistration := errors.Is(e, middleware.ErrNotRegistered)
		if newRegistration {
			// A saved launcher can disappear between sessions. Validate the
			// replacement, not the old target, and retain the scene references.
			updated, e = s.manager.Register(ctx, v)
		}
		if e != nil {
			return nil, e
		}
		v = updated
		if e = put(ctx, s.store, "middleware", v.ID, v); e != nil {
			rollbackCtx := context.WithoutCancel(ctx)
			if newRegistration {
				return nil, errors.Join(e, s.manager.Unregister(rollbackCtx, v.ID))
			}
			_, undo := s.manager.Update(rollbackCtx, old)
			return nil, errors.Join(e, undo)
		}
		return v, nil
	case "middleware.delete":
		if e = validIDs(p.IDs); e != nil {
			return nil, e
		}
		scenes, e := list[Scene](ctx, s.store, "scene")
		if e != nil {
			return nil, e
		}
		var originals []middleware.Instance
		for _, id := range p.IDs {
			for _, scene := range scenes {
				for _, member := range scene.IDs {
					if member == id {
						return nil, fmt.Errorf("请先从场景「%s」移除此实例", scene.Name)
					}
				}
			}
			v, e := get[middleware.Instance](ctx, s.store, "middleware", id)
			if e != nil {
				return nil, e
			}
			originals = append(originals, v)
		}
		var undo []middleware.Instance
		rollback := func() {
			for _, v := range undo {
				_, _ = s.manager.Register(context.WithoutCancel(ctx), v)
			}
		}
		for _, v := range originals {
			e = s.manager.Unregister(ctx, v.ID)
			if e != nil && !errors.Is(e, middleware.ErrNotRegistered) {
				rollback()
				return nil, e
			}
			if e == nil {
				undo = append(undo, v)
			}
		}
		if e = s.store.Delete(ctx, "middleware", p.IDs); e != nil {
			rollback()
			return nil, e
		}
		return done, nil
	case "scene.list":
		items, e := list[Scene](ctx, s.store, "scene")
		return wrapItems(items), e
	case "scene.delete":
		if e = validIDs(p.IDs); e != nil {
			return nil, e
		}
		return done, s.store.Delete(ctx, "scene", p.IDs)
	case "scene.save":
		v, e := decode[Scene](raw)
		if e != nil {
			return nil, e
		}
		if !validateText(v.Name, 200, true) {
			return nil, errors.New("请输入场景名称")
		}
		if e = validIDs(v.IDs); e != nil {
			return nil, e
		}
		for _, id := range v.IDs {
			if _, e = get[middleware.Instance](ctx, s.store, "middleware", id); e != nil {
				return nil, e
			}
		}
		v.ID, e = idForSave(ctx, s.store, "scene", v.ID)
		if e != nil {
			return nil, e
		}
		return v, put(ctx, s.store, "scene", v.ID, v)
	case "scene.run", "middleware.control":
		if p.Operation != "start" && p.Operation != "stop" {
			return nil, errors.New("仅支持启动或停止")
		}
		if action == "scene.run" {
			v, e := get[Scene](ctx, s.store, "scene", p.ID)
			if e != nil {
				return nil, e
			}
			p.IDs = v.IDs
		}
		if e = validIDs(p.IDs); e != nil {
			return nil, e
		}
		inputs := make([]middleware.Instance, 0, len(p.IDs))
		for _, id := range p.IDs {
			v, e := get[middleware.Instance](ctx, s.store, "middleware", id)
			if e != nil {
				return nil, e
			}
			inputs = append(inputs, v)
		}
		for _, v := range inputs {
			_, _ = s.manager.Register(ctx, v)
		}
		// 留出回传逐项结果和审计的时间；超时前已经启停的实例不回滚。
		budget := 2 * time.Minute
		if deadline, ok := ctx.Deadline(); ok {
			budget = min(budget, max(0, time.Until(deadline)-3*time.Second))
		}
		controlCtx, cancel := context.WithTimeout(ctx, budget)
		defer cancel()
		results := make([]outcome, 0, len(p.IDs))
		for _, r := range s.manager.ControlBatch(controlCtx, inputs, p.Operation) {
			results = append(results, outcome{
				ID: r.ID, OK: r.Error == "", Message: r.Error, State: r.Status.State,
				Health: r.Status.Health, Running: r.Status.Running, NotReady: r.NotReady,
			})
		}
		return map[string]any{"results": results}, nil
	}
	return nil, errors.New("未知中间件操作")
}
