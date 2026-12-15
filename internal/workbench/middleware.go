package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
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
	Ports    *[]int `json:"ports,omitempty"`
}

// lockMiddlewareEntries serializes batches and registration changes per entry.
// It reserves all requested entries at once or waits for none of them, so a
// batch containing one busy entry does not hold a gate on the others. Callers
// must take these gates before the global middleware lock.
func (s *Service) lockMiddlewareEntries(ctx context.Context, ids []string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.middlewareEntriesMu.Lock()
		var busy chan struct{}
		for _, id := range ids {
			if busy = s.busyMiddlewareEntries[id]; busy != nil {
				break
			}
		}
		if busy == nil {
			released := make(chan struct{})
			for _, id := range ids {
				s.busyMiddlewareEntries[id] = released
			}
			s.middlewareEntriesMu.Unlock()
			return func() {
				s.middlewareEntriesMu.Lock()
				defer s.middlewareEntriesMu.Unlock()
				for _, id := range ids {
					delete(s.busyMiddlewareEntries, id)
				}
				close(released)
			}, nil
		}
		s.middlewareEntriesMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-busy:
		}
	}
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
	switch action {
	case "middleware.control", "scene.run":
		return s.runMiddlewareControl(ctx, action, p)
	case "middleware.list":
		return s.listMiddleware(ctx)
	}
	// Control holds an entry gate and then briefly takes the global lock, so
	// take the same gate before the global lock in the reverse order.
	saved, e := decode[middleware.Instance](raw)
	switch action {
	case "middleware.save":
		if e != nil {
			return nil, e
		}
		if saved.ID != "" {
			release, err := s.lockMiddlewareEntries(ctx, []string{saved.ID})
			if err != nil {
				return nil, err
			}
			defer release()
		}
	case "middleware.delete":
		release, err := s.lockMiddlewareEntries(ctx, p.IDs)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if e = s.lockMiddleware(ctx); e != nil {
		return nil, e
	}
	defer s.unlockMiddleware()
	switch action {
	case "middleware.save":
		v := saved
		if !validateText(v.Name, 200, true) || !validateText(v.Kind, 100, true) || !validateText(v.Version, 100, false) {
			return nil, errors.New("实例名称、类型或版本无效")
		}
		owner, e := s.duplicateMiddlewareTarget(ctx, v)
		if e != nil {
			return nil, e
		}
		if owner != "" {
			return nil, fmt.Errorf("该程序已由「%s」管理，无需重复登记程序入口", owner)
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
	}
	return nil, errors.New("未知中间件操作")
}

const middlewareListCacheTTL = 2500 * time.Millisecond

func (s *Service) invalidateMiddlewareListCache() {
	s.mwListCacheMu.Lock()
	s.mwListCacheAt = time.Time{}
	s.mwListCacheVal = nil
	s.mwListCacheMu.Unlock()
}

type mwListInflight struct {
	done chan struct{}
	seq  uint64
	val  any
	err  error
}

// listMiddleware probes outside the global lock so a control waiting on one
// entry cannot stall controls or edits of other entries behind a status read.
// Concurrent callers at the same store WriteSeq share a single in-flight probe
// to prevent UI / QuickSearch / MCP stampedes.
func (s *Service) listMiddleware(ctx context.Context) (any, error) {
	curSeq := s.store.WriteSeq()
	s.mwListCacheMu.Lock()
	if s.mwListCacheVal != nil && s.mwListCacheSeq == curSeq && time.Since(s.mwListCacheAt) < middlewareListCacheTTL {
		val := s.mwListCacheVal
		s.mwListCacheMu.Unlock()
		return val, nil
	}
	if fl := s.mwListFlight; fl != nil && fl.seq == curSeq {
		s.mwListCacheMu.Unlock()
		select {
		case <-fl.done:
			return fl.val, fl.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	fl := &mwListInflight{done: make(chan struct{}), seq: curSeq}
	s.mwListFlight = fl
	s.mwListCacheMu.Unlock()

	val, err := s.probeMiddlewareList(ctx, curSeq)
	fl.val, fl.err = val, err
	s.mwListCacheMu.Lock()
	if s.mwListFlight == fl {
		s.mwListFlight = nil
	}
	if err == nil && s.store.WriteSeq() == curSeq {
		s.mwListCacheSeq = curSeq
		s.mwListCacheAt = time.Now()
		s.mwListCacheVal = val
	}
	s.mwListCacheMu.Unlock()
	close(fl.done)
	return val, err
}

func (s *Service) probeMiddlewareList(ctx context.Context, _ uint64) (any, error) {
	if err := s.lockMiddleware(ctx); err != nil {
		return nil, err
	}
	entries, err := list[middleware.Instance](ctx, s.store, "middleware")
	if err != nil {
		s.unlockMiddleware()
		return nil, err
	}
	hasExecutable := false
	for _, item := range entries {
		if item.Mode == middleware.ModeExecutable {
			hasExecutable = true
			break
		}
	}
	if hasExecutable {
		entries = mergeRegisteredMiddleware(ctx, entries)
	}
	details := make([]string, len(entries))
	for i, item := range entries {
		if _, e := s.manager.Register(ctx, item); e != nil {
			details[i] = e.Error()
		}
	}
	s.unlockMiddleware()
	rows := make([]middlewareRow, len(entries))
	for i, item := range entries {
		rows[i] = middlewareRow{Instance: item, Status: "unknown", Ports: []int{}, Detail: details[i]}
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
}

// resolveMiddlewareTargets re-reads saved targets under the global lock and
// re-registers them so control only ever targets entries still on disk.
func (s *Service) resolveMiddlewareTargets(ctx context.Context, ids []string) ([]middleware.Instance, map[string]error, error) {
	if err := s.lockMiddleware(ctx); err != nil {
		return nil, nil, err
	}
	defer s.unlockMiddleware()
	inputs := make([]middleware.Instance, 0, len(ids))
	for _, id := range ids {
		v, err := get[middleware.Instance](ctx, s.store, "middleware", id)
		if err != nil {
			return nil, nil, err
		}
		inputs = append(inputs, v)
	}
	// 记录重新登记失败的真实原因（目标已删除、权限不足等），逐项回传。
	registrationErrors := make(map[string]error)
	for _, v := range inputs {
		if _, err := s.manager.Register(ctx, v); err != nil {
			registrationErrors[v.ID] = err
		}
	}
	return inputs, registrationErrors, nil
}

func (s *Service) runMiddlewareControl(ctx context.Context, action string, p selection) (any, error) {
	if p.Operation != "start" && p.Operation != "stop" {
		return nil, errors.New("仅支持启动或停止")
	}
	if action == "scene.run" {
		if err := s.lockMiddleware(ctx); err != nil {
			return nil, err
		}
		v, err := get[Scene](ctx, s.store, "scene", p.ID)
		s.unlockMiddleware()
		if err != nil {
			return nil, err
		}
		p.IDs = v.IDs
	}
	if err := validIDs(p.IDs); err != nil {
		return nil, err
	}
	release, err := s.lockMiddlewareEntries(ctx, p.IDs)
	if err != nil {
		return nil, err
	}
	defer release()
	inputs, registrationErrors, err := s.resolveMiddlewareTargets(ctx, p.IDs)
	if err != nil {
		return nil, err
	}
	// 留出回传逐项结果和审计的时间；超时前已经启停的实例不回滚。
	budget := 2 * time.Minute
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, max(0, time.Until(deadline)-3*time.Second))
	}
	controlCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	results := make([]outcome, 0, len(inputs))
	control := func(ctx context.Context, i middleware.Instance) (middleware.Status, error) {
		select {
		case s.middlewareControlSlots <- struct{}{}:
		case <-ctx.Done():
			return middleware.Status{}, ctx.Err()
		}
		defer func() { <-s.middlewareControlSlots }()
		return s.manager.Control(ctx, i, p.Operation)
	}
	for _, r := range middleware.RunControlBatch(controlCtx, inputs, control) {
		row := outcome{
			ID: r.ID, OK: r.Error == "", Message: r.Error, State: r.Status.State,
			Health: r.Status.Health, Running: r.Status.Running, NotReady: r.NotReady,
		}
		if regErr := registrationErrors[r.ID]; regErr != nil {
			row.OK = false
			row.Message = regErr.Error()
		}
		if r.Status.State == "stopped" && !r.Status.Running {
			ports := []int{}
			row.Ports = &ports
		} else if r.Status.ListenerError == "" && len(r.Status.Listeners) > 0 {
			seen := make(map[int]bool, len(r.Status.Listeners))
			ports := make([]int, 0, len(r.Status.Listeners))
			for _, l := range r.Status.Listeners {
				if l.Protocol == "tcp" && !seen[l.Port] {
					seen[l.Port] = true
					ports = append(ports, l.Port)
				}
			}
			sort.Ints(ports)
			row.Ports = &ports
		}
		results = append(results, row)
	}
	s.invalidateMiddlewareListCache()
	return map[string]any{"results": results}, nil
}

// mergeRegisteredMiddleware folds a registered program into the service that
// runs it, so one installation is listed once. Service entry resolution matches
// detection, including WinSW wrapper configuration.
func mergeRegisteredMiddleware(ctx context.Context, entries []middleware.Instance) []middleware.Instance {
	return mergeRegisteredEntries(entries, func(service string) []string {
		targets, err := middleware.ServiceTargets(ctx, service)
		if err != nil {
			return nil
		}
		return targets
	})
}

type serviceTargetResolver func(service string) []string

func mergeRegisteredEntries(entries []middleware.Instance, resolve serviceTargetResolver) []middleware.Instance {
	owner := make(map[string]int) // 小写入口路径 -> 服务项下标
	for i, item := range entries {
		if item.Mode != middleware.ModeService {
			continue
		}
		for _, target := range resolve(item.Service) {
			key := strings.ToLower(filepath.Clean(target))
			if _, ok := owner[key]; !ok {
				owner[key] = i
			}
		}
	}
	merged := make([]middleware.Instance, 0, len(entries))
	hidden := make(map[int]bool)
	entry := make(map[int]string)
	for i, item := range entries {
		if item.Mode != middleware.ModeExecutable || strings.TrimSpace(item.Executable) == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(item.Executable))
		index, ok := owner[key]
		if !ok {
			continue
		}
		hidden[i] = true
		if entry[index] == "" {
			entry[index] = item.Executable
		}
	}
	for i, item := range entries {
		if hidden[i] {
			continue
		}
		if item.Entry == "" {
			item.Entry = entry[i]
		}
		merged = append(merged, item)
	}
	return merged
}

// duplicateMiddlewareTarget reports the registered item that already covers an
// executable being saved. It keeps one installation from being registered twice
// as both a Windows service and a loose program entry.
func (s *Service) duplicateMiddlewareTarget(ctx context.Context, candidate middleware.Instance) (string, error) {
	entries, err := list[middleware.Instance](ctx, s.store, "middleware")
	if err != nil {
		return "", err
	}
	return duplicateRegisteredTarget(entries, candidate, func(service string) []string {
		targets, err := middleware.ServiceTargets(ctx, service)
		if err != nil {
			return nil
		}
		return targets
	}), nil
}

func duplicateRegisteredTarget(entries []middleware.Instance, candidate middleware.Instance, resolve serviceTargetResolver) string {
	if candidate.Mode != middleware.ModeExecutable || strings.TrimSpace(candidate.Executable) == "" {
		return ""
	}
	target := strings.ToLower(filepath.Clean(candidate.Executable))
	for _, item := range entries {
		if item.ID == candidate.ID {
			continue
		}
		if item.Mode == middleware.ModeExecutable {
			if strings.TrimSpace(item.Executable) != "" && strings.ToLower(filepath.Clean(item.Executable)) == target {
				return item.Name
			}
			continue
		}
		for _, candidateEntry := range resolve(item.Service) {
			if strings.ToLower(filepath.Clean(candidateEntry)) == target {
				return item.Name
			}
		}
	}
	return ""
}
