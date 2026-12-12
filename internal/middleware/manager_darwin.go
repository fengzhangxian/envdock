//go:build darwin

package middleware

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	ModeService       = "service"
	ModeExecutable    = "executable"
	readinessTimeout  = 45 * time.Second
	probeBatchWorkers = 8
)

var (
	ErrNotRegistered = errors.New("中间件实例未登记或已失效")
	ErrConflict      = errors.New("中间件登记与现有实例冲突")
	ErrNotReady      = errors.New("中间件未确认 TCP 就绪")
)

type Listener struct {
	Protocol string `json:"protocol"`
	Address  string `json:"address"`
	Port     int    `json:"port"`
	PID      uint32 `json:"pid"`
}

type Instance struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	Kind                string   `json:"kind"`
	Version             string   `json:"version"`
	Mode                string   `json:"mode"`
	Service             string   `json:"service"`
	Executable          string   `json:"executable"`
	WorkDir             string   `json:"workDir"`
	Args                []string `json:"args"`
	Entry               string   `json:"entry,omitempty"`
	UnregisteredService bool     `json:"unregisteredService,omitempty"`
	State               string   `json:"state,omitempty"`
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

type darwinManagedProc struct {
	cmd  *exec.Cmd
	pid  int
	done chan struct{}
}

type registration struct {
	instance    Instance
	mu          sync.Mutex
	proc        *darwinManagedProc
	removed     bool
	controlling atomic.Bool
}

// Manager manages registered Homebrew/launchd services and native macOS child processes.
type Manager struct {
	mu      sync.RWMutex
	entries map[string]*registration
}

func New() *Manager { return &Manager{entries: make(map[string]*registration)} }

func findBrewBinary() string {
	for _, candidate := range []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew"} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	if p, err := exec.LookPath("brew"); err == nil {
		return p
	}
	return ""
}

func inferDarwinKind(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(low, "mariadb"):
		return "mariadb"
	case strings.Contains(low, "mysql"):
		return "mysql"
	case strings.Contains(low, "postgres") || strings.Contains(low, "pgsql"):
		return "postgresql"
	case strings.Contains(low, "redis") || strings.Contains(low, "valkey"):
		return "redis"
	case strings.Contains(low, "mongo"):
		return "mongodb"
	case strings.Contains(low, "nginx") || strings.Contains(low, "openresty"):
		return "nginx"
	case strings.Contains(low, "kafka"):
		return "kafka"
	case strings.Contains(low, "rabbit"):
		return "rabbitmq"
	case strings.Contains(low, "elastic"):
		return "elasticsearch"
	case strings.Contains(low, "minio"):
		return "minio"
	case strings.Contains(low, "memcached"):
		return "memcached"
	case strings.Contains(low, "mosquitto") || strings.Contains(low, "emqx"):
		return "mqtt"
	case strings.Contains(low, "nats"):
		return "nats"
	default:
		return "custom"
	}
}

func stableDarwinID(prefix, key string) string {
	sum := sha256.Sum256([]byte(prefix + ":" + strings.ToLower(strings.TrimSpace(key))))
	return hex.EncodeToString(sum[:12])
}

// Detect discovers locally installed Homebrew services and common middleware binaries on macOS.
func (m *Manager) Detect(ctx context.Context) ([]Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []Instance
	seen := make(map[string]bool)

	if brew := findBrewBinary(); brew != "" {
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		raw, err := exec.CommandContext(cctx, brew, "services", "list").Output()
		cancel()
		if err == nil {
			scanner := bufio.NewScanner(strings.NewReader(string(raw)))
			first := true
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				if line == "" {
					continue
				}
				if first {
					first = false
					if strings.HasPrefix(strings.ToLower(line), "name") {
						continue
					}
				}
				fields := strings.Fields(line)
				if len(fields) < 2 {
					continue
				}
				svcName := fields[0]
				kind := inferDarwinKind(svcName)
				if kind == "custom" {
					continue
				}
				st := "stopped"
				if strings.EqualFold(fields[1], "started") {
					st = "running"
				}
				key := "svc:" + strings.ToLower(svcName)
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, Instance{
					ID:      stableDarwinID("brew-svc", svcName),
					Name:    svcName,
					Kind:    kind,
					Mode:    ModeService,
					Service: svcName,
					State:   st,
				})
			}
		}
	}

	// Scan common Homebrew & /usr/local binaries for standalone middleware executables.
	binDirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	knownBins := []struct {
		bin  string
		kind string
		name string
	}{
		{"redis-server", "redis", "Redis"},
		{"mysqld", "mysql", "MySQL"},
		{"postgres", "postgresql", "PostgreSQL"},
		{"mongod", "mongodb", "MongoDB"},
		{"nginx", "nginx", "Nginx"},
		{"minio", "minio", "MinIO"},
		{"memcached", "memcached", "Memcached"},
		{"mosquitto", "mqtt", "Mosquitto"},
		{"nats-server", "nats", "NATS"},
	}
	for _, dir := range binDirs {
		for _, kb := range knownBins {
			full := filepath.Join(dir, kb.bin)
			info, err := os.Stat(full)
			if err != nil || info.IsDir() {
				continue
			}
			key := "bin:" + strings.ToLower(full)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, Instance{
				ID:         stableDarwinID("bin", full),
				Name:       kb.name,
				Kind:       kb.kind,
				Mode:       ModeExecutable,
				Executable: full,
				WorkDir:    dir,
				State:      "stopped",
			})
		}
	}

	return out, nil
}

// ServiceTargets returns executable paths associated with a Homebrew service if discoverable.
func ServiceTargets(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}

func ValidateSpec(i Instance) error {
	_, err := normalizeDarwin(i)
	return err
}

func normalizeDarwin(i Instance) (Instance, error) {
	i.ID = strings.TrimSpace(i.ID)
	i.Name = strings.TrimSpace(i.Name)
	i.Kind = strings.TrimSpace(i.Kind)
	i.Version = strings.TrimSpace(i.Version)
	i.Mode = strings.TrimSpace(i.Mode)
	i.Service = strings.TrimSpace(i.Service)
	i.Executable = strings.TrimSpace(i.Executable)
	i.WorkDir = strings.TrimSpace(i.WorkDir)
	if i.Name == "" || len(i.Name) > 200 {
		return Instance{}, errors.New("中间件名称无效")
	}
	if i.Kind == "" {
		i.Kind = inferDarwinKind(i.Name + " " + i.Service + " " + i.Executable)
	}
	switch i.Mode {
	case ModeService:
		if i.Service == "" || len(i.Service) > 200 || strings.ContainsAny(i.Service, " \t\r\n/\\") {
			return Instance{}, errors.New("服务名称无效")
		}
		i.Executable = ""
		i.WorkDir = ""
		i.Args = nil
	case ModeExecutable:
		if i.Executable == "" || !filepath.IsAbs(i.Executable) {
			return Instance{}, errors.New("程序路径必须为绝对路径")
		}
		i.Executable = filepath.Clean(i.Executable)
		if i.WorkDir != "" {
			if !filepath.IsAbs(i.WorkDir) {
				return Instance{}, errors.New("工作目录必须为绝对路径")
			}
			i.WorkDir = filepath.Clean(i.WorkDir)
		} else {
			i.WorkDir = filepath.Dir(i.Executable)
		}
		i.Service = ""
	default:
		return Instance{}, errors.New("中间件运行方式无效")
	}
	return i, nil
}

func cloneInstance(i Instance) Instance {
	if len(i.Args) > 0 {
		a := make([]string, len(i.Args))
		copy(a, i.Args)
		i.Args = a
	}
	return i
}

func sameTarget(a, b Instance) bool {
	if a.Mode != b.Mode || a.Service != b.Service || a.Executable != b.Executable || a.WorkDir != b.WorkDir || len(a.Args) != len(b.Args) {
		return false
	}
	for idx := range a.Args {
		if a.Args[idx] != b.Args[idx] {
			return false
		}
	}
	return true
}

func validateTarget(i Instance) error {
	if i.Mode == ModeExecutable {
		info, err := os.Stat(i.Executable)
		if err != nil || info.IsDir() {
			return fmt.Errorf("未找到可执行文件：%s", i.Executable)
		}
	}
	return nil
}

func (m *Manager) Register(ctx context.Context, i Instance) (Instance, error) {
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	var err error
	i, err = normalizeDarwin(i)
	if err != nil {
		return Instance{}, err
	}
	if i.ID == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return Instance{}, err
		}
		i.ID = hex.EncodeToString(id[:])
	} else {
		m.mu.RLock()
		if entry := m.entries[i.ID]; entry != nil {
			if sameTarget(i, entry.instance) {
				existing := cloneInstance(entry.instance)
				m.mu.RUnlock()
				return existing, nil
			}
			m.mu.RUnlock()
			return Instance{}, ErrConflict
		}
		m.mu.RUnlock()
	}
	if err := validateTarget(i); err != nil {
		return Instance{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry := m.entries[i.ID]; entry != nil {
		if sameTarget(i, entry.instance) {
			return cloneInstance(entry.instance), nil
		}
		return Instance{}, ErrConflict
	}
	m.entries[i.ID] = &registration{instance: cloneInstance(i)}
	return cloneInstance(i), nil
}

func (m *Manager) Update(ctx context.Context, i Instance) (Instance, error) {
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	var err error
	i, err = normalizeDarwin(i)
	if err != nil {
		return Instance{}, err
	}
	if i.ID == "" {
		return Instance{}, ErrNotRegistered
	}
	if err := validateTarget(i); err != nil {
		return Instance{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.entries[i.ID]
	if entry == nil {
		m.entries[i.ID] = &registration{instance: cloneInstance(i)}
		return cloneInstance(i), nil
	}
	entry.instance = cloneInstance(i)
	return cloneInstance(i), nil
}

func (m *Manager) Unregister(_ context.Context, id string) error {
	m.mu.Lock()
	entry := m.entries[id]
	if entry == nil {
		m.mu.Unlock()
		return ErrNotRegistered
	}
	delete(m.entries, id)
	m.mu.Unlock()

	entry.mu.Lock()
	entry.removed = true
	stopManagedProc(entry)
	entry.mu.Unlock()
	return nil
}

func (m *Manager) lookup(id string) (*registration, error) {
	m.mu.RLock()
	entry := m.entries[id]
	m.mu.RUnlock()
	if entry == nil {
		return nil, ErrNotRegistered
	}
	return entry, nil
}

func (m *Manager) Status(ctx context.Context, i Instance) (Status, error) {
	entry, err := m.lookup(i.ID)
	if err != nil {
		return Status{ID: i.ID, State: "unknown", Health: "unknown", Listeners: []Listener{}}, err
	}
	if entry.controlling.Load() {
		return Status{ID: i.ID, State: "unknown", Health: "unknown", Listeners: []Listener{}}, nil
	}
	return inspectDarwinStatus(ctx, entry, false), nil
}

func (m *Manager) Probe(ctx context.Context, i Instance) (Status, error) {
	entry, err := m.lookup(i.ID)
	if err != nil {
		return Status{ID: i.ID, State: "unknown", Health: "unknown", Listeners: []Listener{}}, err
	}
	if entry.controlling.Load() {
		return Status{ID: i.ID, State: "unknown", Health: "unknown", Listeners: []Listener{}}, nil
	}
	return inspectDarwinStatus(ctx, entry, true), nil
}

func (m *Manager) Control(ctx context.Context, i Instance, action string) (Status, error) {
	entry, err := m.lookup(i.ID)
	if err != nil {
		return Status{}, err
	}
	entry.controlling.Store(true)
	defer entry.controlling.Store(false)

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.removed {
		return Status{}, ErrNotRegistered
	}
	inst := entry.instance

	switch action {
	case "start", "stop", "restart":
	default:
		return Status{}, errors.New("不支持的中间件操作")
	}

	if inst.Mode == ModeService {
		brew := findBrewBinary()
		if brew == "" {
			return Status{}, errors.New("未找到 Homebrew（brew），无法控制 macOS 服务")
		}
		cctx, cancel := context.WithTimeout(ctx, readinessTimeout)
		out, runErr := exec.CommandContext(cctx, brew, "services", action, inst.Service).CombinedOutput()
		cancel()
		if runErr != nil {
			msg := strings.TrimSpace(string(out))
			if msg == "" {
				msg = runErr.Error()
			}
			return inspectDarwinStatusLocked(ctx, entry, true), fmt.Errorf("brew services %s %s 失败：%s", action, inst.Service, msg)
		}
		if action == "start" || action == "restart" {
			time.Sleep(600 * time.Millisecond)
		}
		return inspectDarwinStatusLocked(ctx, entry, true), nil
	}

	// ModeExecutable
	if action == "stop" || action == "restart" {
		stopManagedProc(entry)
		if action == "stop" {
			return inspectDarwinStatusLocked(ctx, entry, false), nil
		}
	}
	if action == "start" || action == "restart" {
		if entry.proc != nil && isProcAlive(entry.proc) {
			return inspectDarwinStatusLocked(ctx, entry, true), nil
		}
		cmd := exec.Command(inst.Executable, inst.Args...)
		cmd.Dir = inst.WorkDir
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			return Status{ID: inst.ID, State: "stopped", Health: "stopped", Listeners: []Listener{}}, fmt.Errorf("启动进程失败：%w", err)
		}
		mp := &darwinManagedProc{cmd: cmd, pid: cmd.Process.Pid, done: make(chan struct{})}
		entry.proc = mp
		go func() {
			_ = cmd.Wait()
			close(mp.done)
		}()
		time.Sleep(500 * time.Millisecond)
		return inspectDarwinStatusLocked(ctx, entry, true), nil
	}
	return inspectDarwinStatusLocked(ctx, entry, true), nil
}

func isProcAlive(mp *darwinManagedProc) bool {
	if mp == nil {
		return false
	}
	select {
	case <-mp.done:
		return false
	default:
		return true
	}
}

func stopManagedProc(entry *registration) {
	mp := entry.proc
	if mp == nil {
		return
	}
	entry.proc = nil
	if !isProcAlive(mp) {
		return
	}
	_ = syscall.Kill(-mp.pid, syscall.SIGTERM)
	select {
	case <-mp.done:
		return
	case <-time.After(4 * time.Second):
	}
	_ = syscall.Kill(-mp.pid, syscall.SIGKILL)
	select {
	case <-mp.done:
	case <-time.After(2 * time.Second):
	}
}

func inspectDarwinStatus(ctx context.Context, entry *registration, probeTCP bool) Status {
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return inspectDarwinStatusLocked(ctx, entry, probeTCP)
}

func inspectDarwinStatusLocked(ctx context.Context, entry *registration, probeTCP bool) Status {
	inst := entry.instance
	st := Status{
		ID:        inst.ID,
		State:     "stopped",
		Health:    "stopped",
		Listeners: []Listener{},
	}

	if inst.Mode == ModeExecutable {
		if entry.proc != nil && isProcAlive(entry.proc) {
			st.Running = true
			st.State = "running"
			st.PID = uint32(entry.proc.pid)
			st.Owned = true
			st.Listeners = darwinListenersForPID(ctx, uint32(entry.proc.pid))
			st.Health = evalDarwinHealth(st.Listeners, probeTCP)
		}
		return st
	}

	// ModeService via Homebrew
	brew := findBrewBinary()
	if brew == "" {
		st.State = "unknown"
		st.Health = "unknown"
		return st
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	raw, err := exec.CommandContext(cctx, brew, "services", "list").Output()
	cancel()
	if err != nil {
		st.State = "unknown"
		st.Health = "unknown"
		return st
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.EqualFold(fields[0], inst.Service) {
			if strings.EqualFold(fields[1], "started") {
				st.Running = true
				st.State = "running"
				st.Health = "ready"
				if pids := darwinPIDsMatchingName(ctx, inst.Service, inst.Kind); len(pids) > 0 {
					st.PID = pids[0]
					st.Listeners = darwinListenersForPIDs(ctx, pids)
					if len(st.Listeners) > 0 {
						st.Health = evalDarwinHealth(st.Listeners, probeTCP)
					}
				}
			}
			break
		}
	}
	return st
}

func evalDarwinHealth(listeners []Listener, probeTCP bool) string {
	if len(listeners) == 0 {
		return "running"
	}
	if !probeTCP {
		return "ready"
	}
	for _, l := range listeners {
		if l.Protocol != "tcp" || l.Port <= 0 {
			continue
		}
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(l.Port))
		conn, err := net.DialTimeout("tcp", addr, 450*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return "ready"
		}
	}
	return "not_ready"
}

func darwinPIDsMatchingName(ctx context.Context, service, kind string) []uint32 {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	out, err := exec.CommandContext(cctx, "/bin/ps", "-axo", "pid=,comm=").Output()
	cancel()
	if err != nil {
		return nil
	}
	tokens := []string{strings.ToLower(service)}
	if kind != "" && kind != "custom" {
		tokens = append(tokens, strings.ToLower(kind))
	}
	var pids []uint32
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pid, err := strconv.ParseUint(fields[0], 10, 32)
		if err != nil {
			continue
		}
		comm := strings.ToLower(filepath.Base(strings.Join(fields[1:], " ")))
		for _, tok := range tokens {
			if tok != "" && strings.Contains(comm, tok) {
				pids = append(pids, uint32(pid))
				break
			}
		}
	}
	return pids
}

func darwinListenersForPID(ctx context.Context, pid uint32) []Listener {
	return darwinListenersForPIDs(ctx, []uint32{pid})
}

func darwinListenersForPIDs(ctx context.Context, pids []uint32) []Listener {
	if len(pids) == 0 {
		return []Listener{}
	}
	pidStrs := make([]string, 0, len(pids))
	for _, p := range pids {
		pidStrs = append(pidStrs, strconv.FormatUint(uint64(p), 10))
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	out, err := exec.CommandContext(cctx, "/usr/sbin/lsof", "-nP", "-a", "-p", strings.Join(pidStrs, ","), "-iTCP", "-sTCP:LISTEN", "-F", "pn").Output()
	cancel()
	if err != nil {
		return []Listener{}
	}
	var listeners []Listener
	seen := make(map[string]bool)
	var curPID uint32
	for _, line := range strings.Split(string(out), "\n") {
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			if v, err := strconv.ParseUint(line[1:], 10, 32); err == nil {
				curPID = uint32(v)
			}
		case 'n':
			raw := strings.TrimSpace(line[1:])
			idx := strings.LastIndexByte(raw, ':')
			if idx < 0 {
				continue
			}
			port, err := strconv.Atoi(raw[idx+1:])
			if err != nil || port <= 0 {
				continue
			}
			host := raw[:idx]
			if host == "*" || host == "" {
				host = "0.0.0.0"
			}
			key := fmt.Sprintf("tcp:%s:%d", host, port)
			if seen[key] {
				continue
			}
			seen[key] = true
			listeners = append(listeners, Listener{
				Protocol: "tcp",
				Address:  host,
				Port:     port,
				PID:      curPID,
			})
		}
	}
	if listeners == nil {
		return []Listener{}
	}
	return listeners
}

func RunControlBatch(ctx context.Context, instances []Instance, control func(context.Context, Instance) (Status, error)) []BatchResult {
	results := make([]BatchResult, len(instances))
	sem := make(chan struct{}, probeBatchWorkers)
	var wg sync.WaitGroup
	for idx, inst := range instances {
		wg.Add(1)
		go func(i int, item Instance) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[i] = BatchResult{ID: item.ID, Error: ctx.Err().Error()}
				return
			}
			st, err := control(ctx, item)
			br := BatchResult{ID: item.ID, Status: st}
			if err != nil {
				br.Error = err.Error()
				br.NotReady = errors.Is(err, ErrNotReady)
			}
			results[i] = br
		}(idx, inst)
	}
	wg.Wait()
	return results
}

func (m *Manager) StatusBatch(ctx context.Context, instances []Instance) []BatchResult {
	return m.runProbeBatch(ctx, instances, false)
}

func (m *Manager) ProbeBatch(ctx context.Context, instances []Instance) []BatchResult {
	return m.runProbeBatch(ctx, instances, true)
}

func (m *Manager) runProbeBatch(ctx context.Context, instances []Instance, probeTCP bool) []BatchResult {
	results := make([]BatchResult, len(instances))
	sem := make(chan struct{}, probeBatchWorkers)
	var wg sync.WaitGroup
	for idx, inst := range instances {
		wg.Add(1)
		go func(i int, item Instance) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[i] = BatchResult{ID: item.ID, Error: ctx.Err().Error()}
				return
			}
			var (
				st  Status
				err error
			)
			if probeTCP {
				st, err = m.Probe(ctx, item)
			} else {
				st, err = m.Status(ctx, item)
			}
			br := BatchResult{ID: item.ID, Status: st}
			if err != nil {
				br.Error = err.Error()
			}
			results[i] = br
		}(idx, inst)
	}
	wg.Wait()
	return results
}
