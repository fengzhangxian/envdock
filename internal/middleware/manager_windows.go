package middleware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ModeService       = "service"
	ModeExecutable    = "executable"
	readinessTimeout  = 30 * time.Second
	probeBatchWorkers = 8
)

var (
	ErrNotRegistered = errors.New("middleware instance is not registered")
	ErrConflict      = errors.New("middleware registration conflicts with an existing instance")
	ErrNotReady      = errors.New("middleware did not reach TCP readiness")
)

type Instance struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Version    string   `json:"version"`
	Mode       string   `json:"mode"`
	Service    string   `json:"service"`
	Executable string   `json:"executable"`
	WorkDir    string   `json:"workDir"`
	Args       []string `json:"args"`
}

type Status struct {
	ID            string     `json:"id"`
	State         string     `json:"state"`
	Running       bool       `json:"running"`
	PID           uint32     `json:"pid"`
	Owned         bool       `json:"owned"`
	Listeners     []Listener `json:"listeners"`
	ListenerError string     `json:"listenerError,omitempty"`
	Health        string     `json:"health"`
}

type BatchResult struct {
	ID       string `json:"id"`
	Status   Status `json:"status"`
	Error    string `json:"error,omitempty"`
	NotReady bool   `json:"notReady,omitempty"`
}

type listenerIdentity struct {
	pids    []uint32
	service string // nonempty only for a confirmed exclusive SCM status candidate
}

type registration struct {
	instance Instance
	mu       sync.Mutex // serializes control, status, and removal of this target
	job      processJob
	removed  bool
}

// Manager keeps only in-memory registrations and Job Object handles. Persistent
// configuration must be loaded and explicitly registered by the caller.
type Manager struct {
	mu      sync.RWMutex
	entries map[string]*registration
}

func New() *Manager { return &Manager{entries: make(map[string]*registration)} }

// Register validates an existing service or executable. It does not create a
// Windows service, spawn a program, or grant privileges. Callers must pass only
// configurations they trust and are authorized to control.
func (m *Manager) Register(ctx context.Context, i Instance) (Instance, error) {
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	var err error
	i, err = normalize(i)
	if err != nil {
		return Instance{}, err
	}
	if i.ID == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return Instance{}, err
		}
		i.ID = hex.EncodeToString(id[:])
	}
	if err := validateTarget(ctx, i); err != nil {
		return Instance{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry := m.entries[i.ID]; entry != nil {
		if !sameTarget(i, entry.instance) {
			return Instance{}, ErrConflict
		}
		return cloneInstance(entry.instance), nil
	}
	for _, entry := range m.entries {
		if sameTarget(i, entry.instance) {
			return Instance{}, ErrConflict
		}
	}
	if m.entries == nil {
		m.entries = make(map[string]*registration)
	}
	m.entries[i.ID] = &registration{instance: cloneInstance(i)}
	return i, nil
}

// Update replaces a registration in place without stopping or launching
// anything. Metadata may change while an owned executable is running;
// its executable path, working directory, and arguments may not.
func (m *Manager) Update(ctx context.Context, i Instance) (Instance, error) {
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	i, err := normalize(i)
	if err != nil {
		return Instance{}, err
	}
	e := m.lookup(i.ID)
	if e == nil {
		return Instance{}, ErrNotRegistered
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.removed {
		return Instance{}, ErrNotRegistered
	}
	if !sameTarget(i, e.instance) {
		pids, err := e.job.pids()
		if err != nil {
			return Instance{}, err
		}
		if len(pids) != 0 {
			return Instance{}, errors.New("stop the owned executable before changing its launch target")
		}
		if err := validateTarget(ctx, i); err != nil {
			return Instance{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, other := range m.entries {
		if other != e && sameTarget(i, other.instance) {
			return Instance{}, ErrConflict
		}
	}
	e.instance = cloneInstance(i)
	return i, nil
}

func validateTarget(ctx context.Context, i Instance) error {
	if i.Mode == ModeService {
		_, err := readService(ctx, i.Service)
		return err
	}
	target, workDir, err := nativeLaunchPaths(i)
	if err != nil {
		return err
	}
	exe, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("executable: %w", err)
	}
	if !exe.Mode().IsRegular() {
		return errors.New("executable is not a regular file")
	}
	dir, err := os.Stat(workDir)
	if err != nil {
		return fmt.Errorf("working directory: %w", err)
	}
	if !dir.IsDir() {
		return errors.New("working directory is not a directory")
	}
	return ctx.Err()
}

// Unregister removes an instance from the control whitelist without stopping
// anything. Stop an owned executable before removing its registration.
func (m *Manager) Unregister(ctx context.Context, id string) error {
	e := m.lookup(id)
	if e == nil {
		return ErrNotRegistered
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.removed {
		return ErrNotRegistered
	}
	pids, err := e.job.pids()
	if err != nil {
		return err
	}
	if len(pids) != 0 {
		return errors.New("stop the owned executable before unregistering it")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e.removed = true
	delete(m.entries, id)
	return nil
}

// ValidateSpec checks the instance configuration without accessing the filesystem or SCM.
func ValidateSpec(i Instance) error {
	_, err := normalize(i)
	return err
}

func normalize(i Instance) (Instance, error) {
	i.ID = strings.TrimSpace(i.ID)
	i.Name = strings.TrimSpace(i.Name)
	i.Mode = strings.ToLower(strings.TrimSpace(i.Mode))
	switch i.Mode {
	case ModeService:
		i.Service = strings.TrimSpace(i.Service)
		if i.Service == "" || strings.ContainsAny(i.Service, "/\\\x00") {
			return Instance{}, errors.New("a local SCM service name is required")
		}
		if i.Name == "" {
			i.Name = i.Service
		}
	case ModeExecutable:
		rawExecutable, rawWorkDir := i.Executable, i.WorkDir
		i.Executable = filepath.Clean(i.Executable)
		script := isBatchScript(i.Executable)
		if !isOrdinaryDrivePath(rawExecutable) || (!strings.EqualFold(filepath.Ext(i.Executable), ".exe") && !script) || strings.ContainsRune(i.Executable, 0) {
			return Instance{}, errors.New("an absolute .exe, .bat, or .cmd path on a local drive is required")
		}
		if i.Service != "" {
			return Instance{}, errors.New("executable registration cannot name a service")
		}
		if i.WorkDir == "" {
			i.WorkDir = filepath.Dir(i.Executable)
		}
		i.WorkDir = filepath.Clean(i.WorkDir)
		if (rawWorkDir != "" && !isOrdinaryDrivePath(rawWorkDir)) || strings.ContainsRune(i.WorkDir, 0) {
			return Instance{}, errors.New("working directory must be absolute and on a local drive")
		}
		for _, arg := range i.Args {
			if strings.ContainsRune(arg, 0) {
				return Instance{}, errors.New("process arguments cannot contain NUL")
			}
		}
		if script {
			if !isSafeBatchText(rawExecutable) || !isSafeBatchText(rawWorkDir) {
				return Instance{}, errors.New("batch path contains a shell metacharacter or control character")
			}
			if _, err := batchArguments(i.Args); err != nil {
				return Instance{}, err
			}
		}
		if i.Name == "" {
			i.Name = filepath.Base(i.Executable)
		}
	default:
		return Instance{}, fmt.Errorf("unsupported middleware mode %q", i.Mode)
	}
	return cloneInstance(i), nil
}

func cloneInstance(i Instance) Instance {
	i.Args = append([]string{}, i.Args...)
	return i
}

func sameTarget(a, b Instance) bool {
	if a.Mode != b.Mode {
		return false
	}
	if a.Mode == ModeService {
		return strings.EqualFold(a.Service, b.Service)
	}
	// Windows directories can be case-sensitive. Comparing the exact path
	// prevents a differently cased executable from reusing a registration.
	return a.Executable == b.Executable && a.WorkDir == b.WorkDir && slices.Equal(a.Args, b.Args)
}

func (m *Manager) lookup(id string) *registration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.entries[id]
}

func initialStatus(id string) Status {
	return Status{ID: id, State: "unknown", Listeners: []Listener{}, Health: "notProbed"}
}

func (m *Manager) Status(ctx context.Context, i Instance) (Status, error) {
	return observeOne(ctx, i, m.statusIdentity, readService, false)
}

func (m *Manager) statusIdentity(ctx context.Context, i Instance) (Status, listenerIdentity, error) {
	s := initialStatus(i.ID)
	if err := ctx.Err(); err != nil {
		return s, listenerIdentity{}, err
	}
	i, err := normalize(i)
	if err != nil {
		return s, listenerIdentity{}, err
	}
	if e := m.lookup(i.ID); e != nil {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.removed {
			return s, listenerIdentity{}, ErrNotRegistered
		}
		if !sameTarget(i, e.instance) {
			return s, listenerIdentity{}, ErrConflict
		}
		return e.statusIdentity(ctx, readService)
	}
	if i.Mode == ModeService {
		return serviceStatusIdentity(ctx, i, readService)
	}
	// Never infer ownership from an image path, PID, or listening port.
	s.State = "unmanaged"
	s.Health = "unavailable"
	return s, listenerIdentity{}, nil
}

// Control considers start and restart successful only when an attributable TCP
// listener accepts a connection. Failure does not roll back an authorized launch;
// the returned Status describes the observed runtime state independently.
func (m *Manager) Control(ctx context.Context, i Instance, action string) (Status, error) {
	s := initialStatus(i.ID)
	if err := ctx.Err(); err != nil {
		return s, err
	}
	if action != "start" && action != "stop" && action != "restart" {
		return s, fmt.Errorf("unsupported middleware action %q", action)
	}
	e := m.lookup(strings.TrimSpace(i.ID))
	if e == nil {
		return s, ErrNotRegistered
	}
	i, err := normalize(i)
	if err != nil {
		return s, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.removed {
		return s, ErrNotRegistered
	}
	if !sameTarget(i, e.instance) {
		return s, ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return s, err
	}
	if e.instance.Mode == ModeService {
		err = controlService(ctx, e.instance.Service, action)
	} else if action == "restart" {
		if err = e.job.stop(ctx); err == nil {
			err = e.job.start(ctx, e.instance)
		}
	} else if action == "start" {
		err = e.job.start(ctx, e.instance)
	} else {
		err = e.job.stop(ctx)
	}
	if err != nil {
		if observed, _, statusErr := e.finalStatusIdentity(ctx, readService); statusErr == nil {
			s = observed
		}
		return s, err
	}
	if action != "stop" {
		return e.waitReady(ctx, readService)
	}
	s, _, err = e.finalStatusIdentity(ctx, readService)
	if err == nil && s.State != "stopped" {
		err = fmt.Errorf("middleware did not stop (state %s, PID %d)", s.State, s.PID)
	}
	return s, err
}

func (e *registration) statusIdentity(ctx context.Context, query serviceReader) (Status, listenerIdentity, error) {
	if e.instance.Mode == ModeService {
		return serviceStatusIdentity(ctx, e.instance, query)
	}
	s := initialStatus(e.instance.ID)
	if err := ctx.Err(); err != nil {
		return s, listenerIdentity{}, err
	}
	pids, err := e.job.pids()
	if err != nil {
		return s, listenerIdentity{}, err
	}
	if len(pids) == 0 {
		s.State, s.Health = "stopped", "unavailable"
		return s, listenerIdentity{}, nil
	}
	s.State, s.Running, s.Owned = "running", true, true
	s.PID = pids[0]
	if slices.Contains(pids, e.job.rootPID) {
		s.PID = e.job.rootPID
	}
	return s, listenerIdentity{pids: pids}, nil
}

// A canceled action may have already changed Windows state. Do a bounded,
// read-only final check rather than lose that state to the original deadline.
func (e *registration) finalStatusIdentity(ctx context.Context, query serviceReader) (Status, listenerIdentity, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	return e.statusIdentity(ctx, query)
}

func (e *registration) waitReady(ctx context.Context, query serviceReader) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	last := initialStatus(e.instance.ID)
	for ctx.Err() == nil {
		s, id, err := e.statusIdentity(ctx, query)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return last, fmt.Errorf("%w: query runtime state: %w", ErrNotReady, err)
		}
		if !s.Running {
			return s, fmt.Errorf("%w: runtime state became %s", ErrNotReady, s.State)
		}
		if len(id.pids) == 0 {
			return s, fmt.Errorf("%w: no attributable listener owner (shared-process service or missing PID)", ErrNotReady)
		}
		out := []BatchResult{{Status: s}}
		sampleListeners(ctx, out, []listenerIdentity{id}, query, true)
		last = out[0].Status
		if last.Health == "reachable" {
			if id.service != "" {
				return last, nil // SCM identity and the live parent chain were rechecked after the probe.
			}
			observed, current, err := e.statusIdentity(ctx, query)
			if err == nil && observed.Running && slices.Equal(id.pids, current.pids) {
				return last, nil
			}
			last.Health = "unknown"
		}
		if waitTransition(ctx) != nil {
			break
		}
	}
	reason := "no attributable TCP listener"
	if last.ListenerError != "" {
		reason = "listener discovery failed: " + last.ListenerError
	} else if last.Health == "unreachable" {
		reason = "TCP connection was not established"
	}
	if observed, _, err := e.finalStatusIdentity(ctx, query); err == nil {
		if observed.Running && observed.PID == last.PID && e.instance.Mode == ModeExecutable {
			observed.Listeners, observed.ListenerError, observed.Health = last.Listeners, last.ListenerError, last.Health
		} else if observed.Running && observed.Health == "notProbed" {
			// A detached observation of the SCM PID alone does not establish
			// that the last readiness result belongs to the same process.
			observed.Health = "unknown"
		}
		last = observed
	}
	return last, fmt.Errorf("%w: %s (state %s, PID %d): %w", ErrNotReady, reason, last.State, last.PID, ctx.Err())
}

// Probe checks a TCP handshake, not application-level readiness.
// UDP-only instances have no TCP probe.
func (m *Manager) Probe(ctx context.Context, i Instance) (Status, error) {
	return observeOne(ctx, i, m.statusIdentity, readService, true)
}

func probeStatus(ctx context.Context, s Status) (Status, error) {
	if !s.Running {
		return s, nil
	}
	var err error
	s.Health, err = probeTCP(ctx, s.Listeners)
	if s.Health != "reachable" && s.ListenerError != "" {
		s.Health = "unknown"
	}
	return s, err
}

func probeTCP(ctx context.Context, listeners []Listener) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	dialer := net.Dialer{Timeout: 350 * time.Millisecond}
	health := "unavailable"
	for _, l := range listeners {
		if l.Protocol != "tcp" {
			continue
		}
		host := l.Address
		switch host {
		case "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(l.Port)))
		if err == nil {
			_ = conn.Close()
			return "reachable", nil
		}
		if err := ctx.Err(); err != nil {
			return "unknown", err
		}
		health = "unreachable"
	}
	if err := ctx.Err(); err != nil {
		return "unknown", err
	}
	return health, nil
}

func runBatch(ctx context.Context, instances []Instance, fn func(context.Context, Instance) (Status, error)) []BatchResult {
	out := make([]BatchResult, 0, len(instances))
	for _, i := range instances {
		s, err := fn(ctx, i)
		r := BatchResult{ID: i.ID, Status: s}
		if err != nil {
			r.Error = err.Error()
			r.NotReady = errors.Is(err, ErrNotReady)
		}
		out = append(out, r)
	}
	return out
}

func (m *Manager) StatusBatch(ctx context.Context, instances []Instance) []BatchResult {
	return observeBatch(ctx, instances, m.statusIdentity, readService, false)
}

type runtimeReader func(context.Context, Instance) (Status, listenerIdentity, error)

func observeOne(ctx context.Context, i Instance, read runtimeReader, query serviceReader, probe bool) (Status, error) {
	s, id, err := read(ctx, i)
	if err != nil {
		return s, err
	}
	out := []BatchResult{{ID: i.ID, Status: s}}
	errs := sampleListeners(ctx, out, []listenerIdentity{id}, query, probe)
	return out[0].Status, errs[0]
}

func observeBatch(ctx context.Context, instances []Instance, read runtimeReader, query serviceReader, probe bool) []BatchResult {
	out := make([]BatchResult, len(instances))
	ids := make([]listenerIdentity, len(instances))
	for n, i := range instances {
		s, id, err := read(ctx, i)
		out[n] = BatchResult{ID: i.ID, Status: s}
		if err != nil {
			out[n].Error = err.Error()
		} else {
			ids[n] = id
		}
	}
	sampleListeners(ctx, out, ids, query, probe)
	return out
}

func sampleListeners(ctx context.Context, out []BatchResult, ids []listenerIdentity, query serviceReader, probe bool) []error {
	sample := serviceListenerSample{make(map[uint32]processIdentity), make(map[int][]processEdge), query}
	defer sample.close()
	sample.collect(ctx, out, ids, snapshotProcesses)
	owners := make(map[uint32][]int)
	for n, id := range ids {
		if out[n].Error != "" || len(id.pids) == 0 {
			continue
		}
		tree, service := sample.trees[n], id.pids
		if id.service != "" {
			if len(tree) != 0 {
				service = servicePIDs(tree)
			} else {
				service = nil // an unverified root must not claim, or later lose, listeners
			}
		}
		for _, pid := range service {
			owners[pid] = append(owners[pid], n)
		}
	}
	mergeBatchListeners(ctx, out, owners, listenersForPIDs)
	errs := make([]error, len(out))
	var probeErrs []error
	if probe {
		probeErrs = probeBatchStatuses(ctx, out, func(ctx context.Context, s Status) (Status, error) {
			if s.Health != "notProbed" {
				return s, nil
			}
			return probeStatus(ctx, s)
		})
	}
	for n, id := range ids {
		var err error
		if probe {
			err = probeErrs[n]
		}
		// Reconfirm the SCM root and every listener owner after the table read
		// so a non-probe status cannot expose a stale or reassigned port.
		if tree := sample.trees[n]; len(tree) != 0 {
			if !sample.retain(ctx, &out[n].Status, id.service, tree) {
				if probe {
					err = fmt.Errorf("%w: %s", ErrNotReady, out[n].Status.ListenerError)
				} else {
					err = errors.New(out[n].Status.ListenerError)
				}
			}
		}
		if err == nil && out[n].Error != "" {
			err = errors.New(out[n].Error)
		} else if err != nil {
			out[n].Error = err.Error()
		}
		errs[n] = err
		out[n].NotReady = probe && errors.Is(err, ErrNotReady)
	}
	return errs
}

func servicePIDs(tree []processEdge) []uint32 {
	pids := make([]uint32, len(tree))
	for n, edge := range tree {
		pids[n] = edge.pid
	}
	return pids
}

// An IP Helper call retrieves a system-wide table, so query each of the four
// tables once per batch and distribute matching rows to their owners.
func mergeBatchListeners(ctx context.Context, out []BatchResult, owners map[uint32][]int,
	read func(context.Context, []uint32) ([]Listener, error)) {
	if len(owners) == 0 {
		return
	}
	pids := make([]uint32, 0, len(owners))
	for pid := range owners {
		pids = append(pids, pid)
	}
	listeners, err := read(ctx, pids)
	if err != nil {
		for _, indices := range owners {
			for _, n := range indices {
				if ctx.Err() != nil {
					out[n].Error = ctx.Err().Error()
				} else {
					out[n].Status.ListenerError = err.Error()
				}
			}
		}
	}
	for _, l := range listeners {
		for _, n := range owners[l.PID] {
			out[n].Status.Listeners = append(out[n].Status.Listeners, l)
		}
	}
}

func (m *Manager) ProbeBatch(ctx context.Context, instances []Instance) []BatchResult {
	return observeBatch(ctx, instances, m.statusIdentity, readService, true)
}

func probeBatchStatuses(ctx context.Context, out []BatchResult, probe func(context.Context, Status) (Status, error)) []error {
	errs := make([]error, len(out))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(probeBatchWorkers, len(out)) {
		workers.Go(func() {
			for n := range jobs {
				status, err := probe(ctx, out[n].Status)
				out[n].Status = status
				errs[n] = err
				if err != nil {
					out[n].Error = err.Error()
				}
			}
		})
	}
	for n := range out {
		if out[n].Error == "" && out[n].Status.Running {
			jobs <- n
		}
	}
	close(jobs)
	workers.Wait()
	return errs
}

func (m *Manager) ControlBatch(ctx context.Context, instances []Instance, action string) []BatchResult {
	return runBatch(ctx, instances, func(ctx context.Context, i Instance) (Status, error) {
		return m.Control(ctx, i, action)
	})
}
