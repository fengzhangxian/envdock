package middleware

import (
	"context"
	"fmt"
	"slices"
	"strings"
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

// Read PPID and creation time together from the same system snapshot, rather
// than trying to match a Toolhelp PID to a process opened later by timestamp order alone.
func snapshotProcesses(ctx context.Context) (processSnapshot, error) {
	for size := uint32(256 << 10); size <= 32<<20; {
		if err := ctx.Err(); err != nil {
			return processSnapshot{}, err
		}
		data := make([]byte, size)
		var used uint32
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&data[0]), size, &used)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH {
			size = max(used, size*2)
			continue
		}
		if err != nil {
			return processSnapshot{}, err
		}
		if used > size {
			return processSnapshot{}, fmt.Errorf("invalid process snapshot size %d", used)
		}
		return parseProcessSnapshot(ctx, data[:used])
	}
	return processSnapshot{}, fmt.Errorf("process snapshot exceeded size limit")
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
				return processSnapshot{}, fmt.Errorf("duplicate PID %d in process snapshot", pid)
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
	return processSnapshot{}, fmt.Errorf("invalid process snapshot entry")
}

type processEdge struct{ pid, parent uint32 }

// Do not trust descendants of a missing, exited or ambiguous parent. In
// particular, an orphan's recorded PPID might now belong to a newer process.
func serviceProcessTree(ctx context.Context, root uint32, snapshot processSnapshot, roots map[uint32]bool,
	pin func(uint32) (processIdentity, error), alive func(processIdentity) bool) ([]processEdge, error) {
	rootProcess, err := pin(root)
	if err != nil || !alive(rootProcess) {
		return nil, fmt.Errorf("service root PID %d cannot be verified", root)
	}
	if rootProcess.created != snapshot.created[root] {
		return nil, fmt.Errorf("service root PID %d changed or is missing from the process snapshot", root)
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
					identityErr = fmt.Errorf("verify service descendant PID %d: %w", pid, err)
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
}

func (s *serviceListenerSample) close() {
	for _, p := range s.processes {
		windows.CloseHandle(p.handle)
	}
}

func (s *serviceListenerSample) alive(pid uint32) bool { return s.processes[pid].alive() }

// Pin the SCM roots before reading a single system process snapshot for the batch.
func (s *serviceListenerSample) collect(ctx context.Context, out []BatchResult, ids []listenerIdentity,
	snapshotFn func(context.Context) (processSnapshot, error)) {
	roots := make(map[uint32]bool)
	names := make(map[uint32]string)
	conflicts := make(map[uint32]bool)
	eligible := make(map[int]uint32)
	pin := func(pid uint32) (processIdentity, error) {
		if p, ok := s.processes[pid]; ok {
			return p, nil
		}
		p, err := openProcessIdentity(pid)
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
		if err != nil {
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
	if err != nil || exclusiveServicePID(ss) != tree[0].pid || !s.alive(tree[0].pid) {
		out.Listeners = []Listener{}
		out.Health = "unknown"
		out.ListenerError = "SCM process identity changed or could not be confirmed"
		if err != nil {
			out.ListenerError += ": " + err.Error()
		}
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
