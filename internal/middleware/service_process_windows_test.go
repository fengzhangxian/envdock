package middleware

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestExclusiveServicePIDRejectsSharedAndIncompleteStates(t *testing.T) {
	own := windows.SERVICE_STATUS_PROCESS{
		ServiceType:  windows.SERVICE_WIN32_OWN_PROCESS,
		CurrentState: windows.SERVICE_RUNNING,
		ProcessId:    1234,
	}
	if pid := exclusiveServicePID(own); pid != 1234 {
		t.Fatalf("exclusive running service PID = %d", pid)
	}
	for name, ss := range map[string]windows.SERVICE_STATUS_PROCESS{
		"shared":  {ServiceType: windows.SERVICE_WIN32_SHARE_PROCESS, CurrentState: windows.SERVICE_RUNNING, ProcessId: 1234},
		"pending": {ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, CurrentState: windows.SERVICE_START_PENDING, ProcessId: 1234},
		"stopped": {ServiceType: windows.SERVICE_WIN32_OWN_PROCESS, CurrentState: windows.SERVICE_STOPPED},
	} {
		if pid := exclusiveServicePID(ss); pid != 0 {
			t.Errorf("%s service produced listener owner PID %d", name, pid)
		}
	}
}

func TestServiceStatusIdentityExcludesSharedProcess(t *testing.T) {
	ctx := context.Background()
	query := func(context.Context, string) (windows.SERVICE_STATUS_PROCESS, error) {
		return windows.SERVICE_STATUS_PROCESS{
			ServiceType:  windows.SERVICE_WIN32_SHARE_PROCESS,
			CurrentState: windows.SERVICE_RUNNING,
			ProcessId:    4321,
		}, nil
	}
	s, id, err := serviceStatusIdentity(ctx, Instance{ID: "shared", Mode: ModeService, Service: "svc"}, query)
	if err != nil || !s.Running || s.PID != 4321 || s.Health != "unavailable" || len(id.pids) != 0 || id.service != "" {
		t.Fatalf("shared service identity: %+v, %+v, %v", s, id, err)
	}
	query = func(context.Context, string) (windows.SERVICE_STATUS_PROCESS, error) {
		return windows.SERVICE_STATUS_PROCESS{
			ServiceType:  windows.SERVICE_WIN32_OWN_PROCESS,
			CurrentState: windows.SERVICE_RUNNING,
			ProcessId:    4321,
		}, nil
	}
	_, id, err = serviceStatusIdentity(ctx, Instance{ID: "own", Mode: ModeService, Service: "svc"}, query)
	if err != nil || len(id.pids) != 1 || id.pids[0] != 4321 || id.service != "svc" {
		t.Fatalf("exclusive service identity: %+v, %v", id, err)
	}
	query = func(context.Context, string) (windows.SERVICE_STATUS_PROCESS, error) {
		return windows.SERVICE_STATUS_PROCESS{}, errors.New("query failed")
	}
	s, id, err = serviceStatusIdentity(ctx, Instance{ID: "error", Mode: ModeService, Service: "svc"}, query)
	if err == nil || s.Running || len(id.pids) != 0 {
		t.Fatalf("service query error was not propagated: %+v, %+v, %v", s, id, err)
	}
}

func rawSnapshotBytes(entries []windows.SYSTEM_PROCESS_INFORMATION) []byte {
	size := int(unsafe.Sizeof(entries[0]))
	return unsafe.Slice((*byte)(unsafe.Pointer(&entries[0])), size*len(entries))
}

func snapshotBytes(entries []windows.SYSTEM_PROCESS_INFORMATION) []byte {
	for n := range entries {
		entries[n].NextEntryOffset = 0
		if n != len(entries)-1 {
			entries[n].NextEntryOffset = uint32(unsafe.Sizeof(entries[0]))
		}
	}
	return rawSnapshotBytes(entries)
}

func TestParseProcessSnapshotKeepsCreationTimesAndPPIDEdges(t *testing.T) {
	data := snapshotBytes([]windows.SYSTEM_PROCESS_INFORMATION{
		{UniqueProcessID: 4, CreateTime: 100},
		{UniqueProcessID: 10, InheritedFromUniqueProcessID: 4, CreateTime: 200},
		{UniqueProcessID: 11, InheritedFromUniqueProcessID: 4, CreateTime: 300},
	})
	snapshot, err := parseProcessSnapshot(context.Background(), data)
	if err != nil || snapshot.created[10] != 200 || len(snapshot.children[4]) != 2 {
		t.Fatalf("parsed snapshot: %+v, %v", snapshot, err)
	}
	if _, err := parseProcessSnapshot(context.Background(), data[:len(data)-1]); err == nil {
		t.Fatal("accepted a truncated process snapshot")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := parseProcessSnapshot(canceled, data); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled snapshot error: %v", err)
	}
	duplicate := snapshotBytes([]windows.SYSTEM_PROCESS_INFORMATION{
		{UniqueProcessID: 4, CreateTime: 100},
		{UniqueProcessID: 4, CreateTime: 200},
	})
	if _, err := parseProcessSnapshot(context.Background(), duplicate); err == nil || !strings.Contains(err.Error(), "duplicate PID") {
		t.Fatalf("duplicate PID error: %v", err)
	}
	corrupt := make([]windows.SYSTEM_PROCESS_INFORMATION, 2)
	corrupt[0].UniqueProcessID, corrupt[0].CreateTime, corrupt[0].NextEntryOffset = 4, 100, 8
	corrupt[1].UniqueProcessID, corrupt[1].CreateTime = 10, 200
	data = rawSnapshotBytes(corrupt)
	binary.LittleEndian.PutUint32(data[:4], 8)
	if _, err := parseProcessSnapshot(context.Background(), data); err == nil {
		t.Fatal("accepted a corrupt NextEntryOffset")
	}
}

func TestServiceProcessTreeRejectsReusedOrOrphanedPIDs(t *testing.T) {
	snapshot := processSnapshot{
		created: map[uint32]uint64{100: 100, 101: 150, 102: 50, 103: 250, 104: 250, 106: 400},
		children: map[uint32][]uint32{
			100: {101, 102, 103, 106},
			101: {104, 106},
		},
	}
	pins := map[uint32]processIdentity{
		100: {created: 100},
		101: {created: 150},
		102: {created: 50},
		103: {created: 251}, // replaced after the snapshot recorded 250
		104: {created: 250},
		106: {created: 400}, // belongs to another service root
	}
	pin := func(pid uint32) (processIdentity, error) {
		p, ok := pins[pid]
		if !ok {
			return processIdentity{}, errors.New("process is gone")
		}
		return p, nil
	}
	isAlive := func(p processIdentity) bool { return p.created == 100 || p.created == 150 || p.created == 250 }
	roots := map[uint32]bool{106: true}

	tree, err := serviceProcessTree(context.Background(), 100, snapshot, roots, pin, isAlive)
	if err != nil {
		t.Fatal(err)
	}
	got := servicePIDs(tree)
	if len(got) != 3 || got[0] != 100 || got[1] != 101 || got[2] != 104 {
		t.Fatalf("accepted PIDs %v; want root, live child, live grandchild", got)
	}

	snapshot.created[100] = 99
	if _, err := serviceProcessTree(context.Background(), 100, snapshot, roots, pin, isAlive); err == nil {
		t.Fatal("accepted a root that differs from the snapshot")
	}
	snapshot.created[100] = 100
	dead := func(processIdentity) bool { return false }
	if _, err := serviceProcessTree(context.Background(), 100, snapshot, roots, pin, dead); err == nil {
		t.Fatal("accepted an exited service root")
	}
	live := liveServiceOwners(tree, func(uint32) bool { return true })
	if !live[100] || !live[101] || !live[104] {
		t.Fatalf("live service owners: %v", live)
	}
	if live := liveServiceOwners(tree, func(pid uint32) bool { return pid != 101 }); live[104] {
		t.Fatalf("retained a grandchild whose parent exited: %v", live)
	}
}

func TestServiceListenerSampleReconfirmations(t *testing.T) {
	ctx := context.Background()
	pid := uint32(os.Getpid())
	p, err := openProcessIdentity(pid)
	if err != nil {
		t.Fatal(err)
	}
	sample := serviceListenerSample{
		processes: map[uint32]processIdentity{pid: p},
		query: func(_ context.Context, name string) (windows.SERVICE_STATUS_PROCESS, error) {
			return windows.SERVICE_STATUS_PROCESS{
				ServiceType:  windows.SERVICE_WIN32_OWN_PROCESS,
				CurrentState: windows.SERVICE_RUNNING,
				ProcessId:    pid,
			}, nil
		},
	}
	defer sample.close()

	s := Status{Listeners: []Listener{{Protocol: "tcp", Port: 1, PID: pid}}, Health: "reachable"}
	if !sample.retain(ctx, &s, "svc", []processEdge{{pid: pid}}) || len(s.Listeners) != 1 || s.Health != "reachable" {
		t.Fatalf("confirmed owner was dropped: %+v", s)
	}

	sample.query = func(context.Context, string) (windows.SERVICE_STATUS_PROCESS, error) {
		return windows.SERVICE_STATUS_PROCESS{}, errors.New("SCM query failed")
	}
	s = Status{Listeners: []Listener{{Protocol: "tcp", Port: 1, PID: pid}}, Health: "reachable"}
	if sample.retain(ctx, &s, "svc", []processEdge{{pid: pid}}) || len(s.Listeners) != 0 || s.Health != "unknown" {
		t.Fatalf("stale identity was retained: %+v", s)
	}

	sample.query = func(context.Context, string) (windows.SERVICE_STATUS_PROCESS, error) {
		return windows.SERVICE_STATUS_PROCESS{
			ServiceType:  windows.SERVICE_WIN32_OWN_PROCESS,
			CurrentState: windows.SERVICE_RUNNING,
			ProcessId:    pid + 1,
		}, nil
	}
	s = Status{Listeners: []Listener{{Protocol: "tcp", Port: 1, PID: pid}}, Health: "reachable"}
	if sample.retain(ctx, &s, "svc", []processEdge{{pid: pid}}) || len(s.Listeners) != 0 || !strings.Contains(s.ListenerError, "changed") {
		t.Fatalf("reassigned SCM PID was retained: %+v", s)
	}

	sample.query = func(context.Context, string) (windows.SERVICE_STATUS_PROCESS, error) {
		return windows.SERVICE_STATUS_PROCESS{
			ServiceType:  windows.SERVICE_WIN32_OWN_PROCESS,
			CurrentState: windows.SERVICE_RUNNING,
			ProcessId:    pid,
		}, nil
	}
	orphan := uint32(^uint32(0) - 1)
	s = Status{Listeners: []Listener{{Protocol: "tcp", Port: 1, PID: orphan}}, Health: "reachable"}
	tree := []processEdge{{pid: pid}, {pid: orphan, parent: pid}}
	if sample.retain(ctx, &s, "svc", tree) || len(s.Listeners) != 0 || s.Health != "unknown" {
		t.Fatalf("exited listener owner was retained: %+v", s)
	}
}
