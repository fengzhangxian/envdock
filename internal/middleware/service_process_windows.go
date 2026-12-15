package middleware

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// A PID alone is not an identity. Keep the handle through listener discovery
// and probing, and use creation times to corroborate system snapshot PPID edges.
type processIdentity struct {
	handle  windows.Handle
	created uint64
}

func filetimeTicks(t windows.Filetime) uint64 {
	return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime)
}

func openProcessIdentity(pid uint32) (processIdentity, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return processIdentity{}, err
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		windows.CloseHandle(h)
		return processIdentity{}, err
	}
	return processIdentity{h, filetimeTicks(created)}, nil
}

func (p processIdentity) alive() bool {
	if p.handle == 0 || p.created == 0 {
		return false
	}
	state, err := windows.WaitForSingleObject(p.handle, 0)
	return err == nil && state == uint32(windows.WAIT_TIMEOUT)
}

type processSnapshot struct {
	created  map[uint32]uint64
	children map[uint32][]uint32
}

var lastProcessSnapshotSize atomic.Uint32

// Read PPID and creation time together from the same system snapshot, rather
// than trying to match a Toolhelp PID to a process opened later by timestamp order alone.
func snapshotProcesses(ctx context.Context) (processSnapshot, error) {
	initSize := lastProcessSnapshotSize.Load()
	if initSize < 256<<10 || initSize > 32<<20 {
		initSize = 512 << 10
	}
	for size := initSize; size <= 32<<20; {
		if err := ctx.Err(); err != nil {
			return processSnapshot{}, err
		}
		data := make([]byte, size)
		var used uint32
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&data[0]), size, &used)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH {
			size = max(used+64<<10, size*2)
			continue
		}
		if err != nil {
			return processSnapshot{}, err
		}
		if used > size {
			return processSnapshot{}, fmt.Errorf("进程快照大小无效：%d", used)
		}
		if next := used + 128<<10; next <= 32<<20 {
			lastProcessSnapshotSize.Store(next)
		}
		return parseProcessSnapshot(ctx, data[:used])
	}
	return processSnapshot{}, fmt.Errorf("进程快照超过大小上限")
}

func parseProcessSnapshot(ctx context.Context, data []byte) (processSnapshot, error) {
	snapshot := processSnapshot{make(map[uint32]uint64), make(map[uint32][]uint32)}
	const minSize = int(unsafe.Sizeof(windows.SYSTEM_PROCESS_INFORMATION{}))
	const alignment = int(unsafe.Alignof(windows.SYSTEM_PROCESS_INFORMATION{}))
	for len(data) >= minSize {
		if err := ctx.Err(); err != nil {
			return processSnapshot{}, err
		}
		entry := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&data[0]))
		pid, ppid := uint32(entry.UniqueProcessID), uint32(entry.InheritedFromUniqueProcessID)
		if pid != 0 {
			if _, duplicate := snapshot.created[pid]; duplicate {
				return processSnapshot{}, fmt.Errorf("进程快照中出现重复 PID %d", pid)
			}
			snapshot.created[pid] = uint64(entry.CreateTime)
			if ppid != 0 {
				snapshot.children[ppid] = append(snapshot.children[ppid], pid)
			}
		}
		if entry.NextEntryOffset == 0 {
			return snapshot, nil
		}
		next := int(entry.NextEntryOffset)
		if next < minSize || next%alignment != 0 || next > len(data)-minSize {
			break
		}
		data = data[next:]
	}
	return processSnapshot{}, fmt.Errorf("进程快照条目无效")
}

type processEdge struct{ pid, parent uint32 }

// Do not trust descendants of a missing, exited or ambiguous parent. In
// particular, an orphan's recorded PPID might now belong to a newer process.
func serviceProcessTree(ctx context.Context, root uint32, snapshot processSnapshot, roots map[uint32]bool,
	pin func(uint32) (processIdentity, error), alive func(processIdentity) bool) ([]processEdge, error) {
	rootProcess, err := pin(root)
	if err != nil || !alive(rootProcess) {
		return nil, fmt.Errorf("无法确认服务主进程 PID %d", root)
	}
	if rootProcess.created != snapshot.created[root] {
		return nil, fmt.Errorf("服务主进程 PID %d 已变化或不在进程快照中", root)
	}
	tree := []processEdge{{pid: root}}
	accepted := map[uint32]bool{root: true}
	pinned := map[uint32]processIdentity{root: rootProcess}
	var identityErr error
	for n := 0; n < len(tree); n++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parent := tree[n].pid
		p := pinned[parent]
		for _, pid := range snapshot.children[parent] {
			if accepted[pid] || roots[pid] {
				continue
			}
			child, err := pin(pid)
			if err != nil {
				if identityErr == nil {
					identityErr = fmt.Errorf("确认服务子进程 PID %d 失败：%w", pid, err)
				}
				continue
			}
			// Strict ordering rejects orphans of an earlier process with the
			// same PPID. Equality with the snapshot rejects replaced entries.
			if !alive(child) || child.created <= p.created || child.created != snapshot.created[pid] {
				continue
			}
			accepted[pid] = true
			pinned[pid] = child
			tree = append(tree, processEdge{pid, parent})
		}
	}
	return tree, identityErr
}

func liveServiceOwners(tree []processEdge, alive func(uint32) bool) map[uint32]bool {
	live := make(map[uint32]bool, len(tree))
	for _, edge := range tree {
		if (edge.parent == 0 || live[edge.parent]) && alive(edge.pid) {
			live[edge.pid] = true
		}
	}
	return live
}

type serviceListenerSample struct {
	processes map[uint32]processIdentity
	trees     map[int][]processEdge
	query     serviceReader
	unopened  map[uint32]uint64 // only SCM roots; never infer their descendants
	denied    map[int]uint32    // batch index of roots whose handle Windows refused
}

func newServiceListenerSample(query serviceReader) serviceListenerSample {
	return serviceListenerSample{
		processes: make(map[uint32]processIdentity),
		trees:     make(map[int][]processEdge),
		query:     query,
		unopened:  make(map[uint32]uint64),
		denied:    make(map[int]uint32),
	}
}

func (s *serviceListenerSample) close() {
	for _, p := range s.processes {
		windows.CloseHandle(p.handle)
	}
}

func (s *serviceListenerSample) alive(pid uint32) bool {
	return s.unopened[pid] != 0 || s.processes[pid].alive()
}

// With no process handle, match the creation time again after sampling the
// listener table and probing. A missing snapshot fails closed for these roots.
func (s *serviceListenerSample) recheckUnopened(ctx context.Context, snapshotFn func(context.Context) (processSnapshot, error)) {
	if len(s.unopened) == 0 {
		return
	}
	snapshot, err := snapshotFn(ctx)
	if err != nil {
		clear(s.unopened)
		return
	}
	for pid, created := range s.unopened {
		if snapshot.created[pid] != created {
			delete(s.unopened, pid)
		}
	}
}

// Pin SCM roots when Windows allows it, then read one process snapshot for the batch.
func (s *serviceListenerSample) collect(ctx context.Context, out []BatchResult, ids []listenerIdentity,
	snapshotFn func(context.Context) (processSnapshot, error), open func(uint32) (processIdentity, error)) {
	roots := make(map[uint32]bool)
	names := make(map[uint32]string)
	conflicts := make(map[uint32]bool)
	eligible := make(map[int]uint32)
	denied := make(map[int]bool)
	pin := func(pid uint32) (processIdentity, error) {
		if p, ok := s.processes[pid]; ok {
			return p, nil
		}
		p, err := open(pid)
		if err == nil {
			s.processes[pid] = p
		}
		return p, err
	}
	for n, id := range ids {
		if id.service == "" || len(id.pids) == 0 || ctx.Err() != nil {
			continue
		}
		pid := id.pids[0]
		roots[pid] = true
		if name, exists := names[pid]; exists && !strings.EqualFold(name, id.service) {
			conflicts[pid] = true
		}
		names[pid] = id.service
		p, err := pin(pid)
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			eligible[n], denied[n] = pid, true
		} else if err != nil {
			out[n].Status.ListenerError = fmt.Sprintf("open SCM process PID %d: %v", pid, err)
		} else if !p.alive() {
			out[n].Status.ListenerError = fmt.Sprintf("SCM process PID %d is not live", pid)
		} else {
			eligible[n] = pid
		}
	}
	if len(eligible) == 0 {
		return
	}
	snapshot, snapshotErr := snapshotFn(ctx)
	for n, pid := range eligible {
		if conflicts[pid] {
			out[n].Status.ListenerError = fmt.Sprintf("multiple services reported SCM PID %d", pid)
			continue
		}
		if snapshotErr != nil {
			// Without creation times, neither the root listener nor descendants
			// can be confirmed to belong to this service instance.
			out[n].Status.ListenerError = fmt.Sprintf("read process snapshot: %v", snapshotErr)
			continue
		}
		if denied[n] {
			s.denied[n] = pid
			if created := snapshot.created[pid]; created != 0 {
				s.unopened[pid] = created
			} else {
				out[n].Status.ListenerError = fmt.Sprintf("SCM process PID %d is not in the process snapshot", pid)
			}
			continue
		}
		tree, err := serviceProcessTree(ctx, pid, snapshot, roots, pin, processIdentity.alive)
		if err != nil {
			out[n].Status.ListenerError = err.Error()
		}
		if len(tree) != 0 {
			s.trees[n] = tree
		}
	}
}

func (s *serviceListenerSample) retain(ctx context.Context, out *Status, service string, tree []processEdge) bool {
	ss, err := s.query(ctx, service)
	if err != nil {
		out.Listeners = []Listener{}
		out.Health = "unknown"
		out.ListenerError = "无法确认服务进程身份：" + err.Error()
		return false
	}
	if exclusiveServicePID(ss) != tree[0].pid || !s.alive(tree[0].pid) {
		out.Listeners = []Listener{}
		out.Health = "unknown"
		out.ListenerError = "服务进程已变化或退出，监听归属无法确认"
		return false
	}
	live := liveServiceOwners(tree, s.alive)
	previous := len(out.Listeners)
	out.Listeners = slices.DeleteFunc(out.Listeners, func(l Listener) bool { return !live[l.PID] })
	if previous != len(out.Listeners) {
		out.Health = "unknown"
		out.ListenerError = "a service listener owner or its parent exited"
		return false
	}
	return true
}

// An unopened root can only prove its own listeners. Keep the SCM PID and the
// snapshot creation time equal, and drop every row another process owns.
func (s *serviceListenerSample) retainRoot(ctx context.Context, out *Status, service string, pid uint32) bool {
	ss, err := s.query(ctx, service)
	if err != nil {
		out.Listeners = []Listener{}
		out.Health = "unknown"
		out.ListenerError = "无法确认服务进程身份：" + err.Error()
		return false
	}
	if exclusiveServicePID(ss) != pid || s.unopened[pid] == 0 {
		out.Listeners = []Listener{}
		out.Health = "unknown"
		out.ListenerError = "服务进程已变化或退出，监听归属无法确认"
		return false
	}
	previous := len(out.Listeners)
	out.Listeners = slices.DeleteFunc(out.Listeners, func(l Listener) bool { return l.PID != pid })
	if previous != len(out.Listeners) {
		out.Listeners = []Listener{}
		out.Health = "unknown"
		out.ListenerError = "监听归属在采样期间变化"
		return false
	}
	return true
}
