package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Detect inventories installed middleware without registering candidates or running
// any discovered executable. An error may accompany usable partial results.
func (m *Manager) Detect(ctx context.Context) ([]Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	programFiles := []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramW6432")}
	var (
		services    []windowsDetection
		serviceErr  error
		executables []windowsDetection
		exeErr      error
		wg          sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		services, serviceErr = detectWindowsServices(ctx)
	}()
	go func() {
		defer wg.Done()
		executables, exeErr = detectWindowsExecutables(ctx, programFiles, filepath.SplitList(os.Getenv("PATH")), windowsFixedDriveRoots())
	}()
	wg.Wait()
	candidates := mergeWindowsDetections(services, executables)
	for i := range candidates {
		if ctx.Err() != nil {
			break
		}
		if candidates[i].versionPath != "" {
			candidates[i].instance.Version = windowsExecutableVersion(candidates[i].versionPath)
		}
	}
	instances := make([]Instance, 0, len(candidates))
	for _, candidate := range candidates {
		instances = append(instances, candidate.instance)
	}
	markUnregisteredExecutables(instances, programFiles)
	return instances, errors.Join(serviceErr, exeErr, ctx.Err())
}

type windowsDetection struct {
	instance Instance
	// The service command is just detection evidence, not a command to run.
	binary      string
	versionPath string
	// targets 是服务包装器实际运行的程序入口，用于与重复的可执行候选合并。
	targets []string
}

type windowsMiddlewareProduct struct {
	kind, name string
}

var windowsMiddlewareExecutables = map[string]windowsMiddlewareProduct{
	"mysqld.exe":       {"mysql", "MySQL"},
	"mariadbd.exe":     {"mariadb", "MariaDB"},
	"postgres.exe":     {"postgresql", "PostgreSQL"},
	"redis-server.exe": {"redis", "Redis"},
	"memurai.exe":      {"redis", "Memurai"},
	"mongod.exe":       {"mongodb", "MongoDB"},
	"minio.exe":        {"minio", "MinIO"},
	"nginx.exe":        {"nginx", "NGINX"},
	"httpd.exe":        {"apache", "Apache HTTP Server"},
}

// windowsMiddlewareScripts are portable launch scripts that identify a product
// without a recognizable executable name, such as Kafka on the JVM.
var windowsMiddlewareScripts = map[string]windowsMiddlewareProduct{
	"elasticsearch.bat":          {"elasticsearch", "Elasticsearch"},
	"emqx.cmd":                   {"emqx", "EMQX"},
	"emqx.bat":                   {"emqx", "EMQX"},
	"kafka-server-start.bat":     {"kafka", "Kafka"},
	"zookeeper-server-start.bat": {"zookeeper", "ZooKeeper"},
	"rabbitmq-server.bat":        {"rabbitmq", "RabbitMQ"},
}

// windowsMiddlewareKeywords classify wrapper services whose own binary does not
// identify the product, for example a WinSW wrapper such as CodexEMQX532.exe.
// Only the service or display name is used, and the user still confirms the
// registration before anything can be controlled.
var windowsMiddlewareKeywords = []struct {
	keyword string
	product windowsMiddlewareProduct
}{
	{"elasticsearch", windowsMiddlewareProduct{"elasticsearch", "Elasticsearch"}},
	{"kafka", windowsMiddlewareProduct{"kafka", "Kafka"}},
	{"emqx", windowsMiddlewareProduct{"emqx", "EMQX"}},
	{"rabbitmq", windowsMiddlewareProduct{"rabbitmq", "RabbitMQ"}},
	{"postgresql", windowsMiddlewareProduct{"postgresql", "PostgreSQL"}},
	{"mongodb", windowsMiddlewareProduct{"mongodb", "MongoDB"}},
	{"redis", windowsMiddlewareProduct{"redis", "Redis"}},
	{"memurai", windowsMiddlewareProduct{"redis", "Memurai"}},
	{"mariadb", windowsMiddlewareProduct{"mariadb", "MariaDB"}},
	{"mysql", windowsMiddlewareProduct{"mysql", "MySQL"}},
	{"zookeeper", windowsMiddlewareProduct{"zookeeper", "ZooKeeper"}},
	{"nacos", windowsMiddlewareProduct{"nacos", "Nacos"}},
	{"minio", windowsMiddlewareProduct{"minio", "MinIO"}},
	{"clickhouse", windowsMiddlewareProduct{"clickhouse", "ClickHouse"}},
}

func windowsMiddlewareKeyword(name, displayName string) windowsMiddlewareProduct {
	text := strings.ToLower(name + " " + displayName)
	for _, entry := range windowsMiddlewareKeywords {
		if strings.Contains(text, entry.keyword) {
			return entry.product
		}
	}
	return windowsMiddlewareProduct{}
}

func windowsMiddlewareNameRelevant(name string) bool {
	lower := strings.ToLower(name)
	for _, entry := range windowsMiddlewareKeywords {
		if strings.Contains(lower, entry.keyword) {
			return true
		}
	}
	return false
}

func windowsMiddlewareExecutable(path, service string) windowsMiddlewareProduct {
	base := strings.ToLower(filepath.Base(path))
	if base == "mysqld.exe" {
		if strings.HasPrefix(strings.ToLower(service), "mariadb") {
			return windowsMiddlewareExecutables["mariadbd.exe"]
		}
		for _, part := range strings.Split(strings.ToLower(filepath.ToSlash(filepath.Dir(path))), "/") {
			if part == "mariadb" || strings.HasPrefix(part, "mariadb ") {
				return windowsMiddlewareExecutables["mariadbd.exe"]
			}
		}
	}
	return windowsMiddlewareExecutables[base]
}

func detectWindowsService(name, displayName, command string) (windowsDetection, bool) {
	if strings.Contains(command, "%") {
		if expanded, err := registry.ExpandString(command); err == nil {
			command = expanded
		} else {
			command = ""
		}
	}
	var product windowsMiddlewareProduct
	binary := ""
	versionPath := ""
	// The command line only identifies the product. The service itself remains
	// the control target, so an unparseable or wrapper command line can still be
	// classified from the service or display name below.
	if args, err := windows.DecomposeCommandLine(strings.TrimLeft(command, " \t")); err == nil && len(args) > 0 && filepath.IsAbs(args[0]) {
		binary = filepath.Clean(args[0])
		product = windowsMiddlewareExecutable(binary, name)
		versionPath = binary
		if product.kind == "" {
			versionPath = "" // wrapper version would describe the wrapper, not the product
			switch strings.ToLower(filepath.Base(binary)) {
			case "pg_ctl.exe":
				product = windowsMiddlewareProduct{"postgresql", "PostgreSQL"}
				versionPath = filepath.Join(filepath.Dir(binary), "postgres.exe")
			case "elasticsearch-service-x64.exe", "elasticsearch-service-x86.exe":
				product = windowsMiddlewareProduct{"elasticsearch", "Elasticsearch"}
			case "erlsrv.exe":
				if strings.EqualFold(name, "RabbitMQ") || strings.EqualFold(displayName, "RabbitMQ") {
					product = windowsMiddlewareProduct{"rabbitmq", "RabbitMQ"}
				}
			}
		}
	}
	if product.kind == "" {
		// WinSW, NSSM and cmd.exe wrappers do not identify the product by binary
		// name; the service or display name still does.
		product = windowsMiddlewareKeyword(name, displayName)
		versionPath = ""
	}
	if product.kind == "" {
		return windowsDetection{}, false
	}
	if displayName == "" {
		displayName = name
	}
	instance := Instance{Name: displayName, Kind: product.kind, Mode: ModeService, Service: name}
	if versionPath == "" {
		instance.Version = windowsVersionToken(displayName)
	}
	return windowsDetection{
		instance:    instance,
		binary:      binary,
		versionPath: versionPath,
		targets:     serviceEntryTargets(binary),
	}, true
}

func detectWindowsServices(ctx context.Context) ([]windowsDetection, error) {
	handle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_ENUMERATE_SERVICE|windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, fmt.Errorf("无法打开 Windows 服务清单：%w", err)
	}
	defer windows.CloseServiceHandle(handle)

	// EnumServicesStatusEx permits at most 256 KiB per call. Use its resume
	// handle so large service inventories are not silently truncated.
	buf := make([]byte, 256*1024)
	var resume, remaining, count uint32
	var candidates []windowsDetection
	var firstQueryErr error
	failed := 0
	var enumErr error
	for ctx.Err() == nil {
		previous := resume
		err := windows.EnumServicesStatusEx(handle, windows.SC_ENUM_PROCESS_INFO, windows.SERVICE_WIN32,
			windows.SERVICE_STATE_ALL, &buf[0], uint32(len(buf)), &remaining, &count, &resume, nil)
		if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
			enumErr = fmt.Errorf("无法枚举 Windows 服务：%w", err)
			break
		}
		entries := unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buf[0])), int(count))
		for _, entry := range entries {
			if ctx.Err() != nil {
				break
			}
			name := windows.UTF16PtrToString(entry.ServiceName)
			command, queryErr := detectWindowsServiceCommand(handle, entry.ServiceName)
			if queryErr != nil {
				if !skippableServiceConfig(queryErr) {
					failed++
					if firstQueryErr == nil {
						firstQueryErr = fmt.Errorf("%s：%w", name, queryErr)
					}
				}
				continue
			}
			candidate, ok := detectWindowsService(name, windows.UTF16PtrToString(entry.DisplayName), command)
			if ok {
				candidate.instance.State = serviceStateName(entry.ServiceStatusProcess.CurrentState)
				candidates = append(candidates, candidate)
			}
		}
		if err == nil {
			break
		}
		if count == 0 || resume == previous {
			enumErr = fmt.Errorf("枚举 Windows 服务未取得进展：%w", err)
			break
		}
	}
	if failed != 0 {
		enumErr = errors.Join(enumErr, fmt.Errorf("有 %d 个 Windows 服务的配置无法读取（首个：%w）", failed, firstQueryErr))
	}
	return candidates, enumErr
}

// skippableServiceConfig reports query errors that only mean this account may
// not inspect one service. Per-user and protected services deny
// SERVICE_QUERY_CONFIG to standard users; EnvDock could not register or control
// them either, so detection skips them instead of reporting a partial failure.
func skippableServiceConfig(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) ||
		errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE)
}

func detectWindowsServiceCommand(manager windows.Handle, name *uint16) (string, error) {
	handle, err := windows.OpenService(manager, name, windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return "", err
	}
	defer windows.CloseServiceHandle(handle)
	// Keep the native structure aligned; a stack byte array need not be.
	var buf [8192 / 8]uint64 // Maximum size accepted by QueryServiceConfig.
	config := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
	var required uint32
	if err := windows.QueryServiceConfig(handle, config, uint32(unsafe.Sizeof(buf)), &required); err != nil {
		return "", err
	}
	return windows.UTF16PtrToString(config.BinaryPathName), nil
}

// errorUntrustedMountPoint is Win32 ERROR_UNTRUSTED_MOUNT_POINT (448).
// Windows RedirectionGuard returns it when an elevated process traverses a
// user-owned junction or mount point (such as a PATH entry under %USERPROFILE%).
const errorUntrustedMountPoint syscall.Errno = 448

// skippableExecutableProbe reports filesystem errors that only mean one
// candidate path or PATH directory cannot be traversed or inspected by this
// process. EnvDock could not launch through such paths either, so detection
// skips them instead of surfacing noisy partial-failure warnings.
func skippableExecutableProbe(err error) bool {
	return errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, os.ErrPermission) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, errorUntrustedMountPoint) ||
		errors.Is(err, windows.ERROR_MOUNT_POINT_NOT_RESOLVED) ||
		errors.Is(err, windows.ERROR_CANT_ACCESS_FILE) ||
		errors.Is(err, windows.ERROR_CANT_RESOLVE_FILENAME) ||
		errors.Is(err, windows.ERROR_INVALID_REPARSE_DATA) ||
		errors.Is(err, windows.ERROR_REPARSE_TAG_INVALID) ||
		errors.Is(err, windows.ERROR_REPARSE_TAG_MISMATCH) ||
		errors.Is(err, windows.ERROR_REPARSE_POINT_ENCOUNTERED) ||
		errors.Is(err, windows.ERROR_BAD_PATHNAME) ||
		errors.Is(err, windows.ERROR_INVALID_NAME) ||
		errors.Is(err, windows.ERROR_DIRECTORY) ||
		errors.Is(err, windows.ERROR_NOT_READY)
}

// No current-directory, UNC or mapped network drive probes. PATH is an
// inventory hint only; the returned executable must be explicitly registered.
func detectWindowsExecutables(ctx context.Context, programFiles, pathDirs, scanRoots []string) ([]windowsDetection, error) {
	var candidates []windowsDetection
	var scanErr error
	seen := make(map[string]bool)
	runningImages := runningProcessImages(ctx)
	probe := func(path string) {
		if ctx.Err() != nil {
			return
		}
		path = filepath.Clean(path)
		key := strings.ToLower(path)
		if seen[key] {
			return
		}
		seen[key] = true
		info, err := os.Stat(path)
		if err != nil {
			if !skippableExecutableProbe(err) {
				scanErr = errors.Join(scanErr, fmt.Errorf("检查中间件程序失败：%w", err))
			}
			return
		}
		if !info.Mode().IsRegular() {
			return
		}
		base := strings.ToLower(filepath.Base(path))
		product := windowsMiddlewareExecutable(path, "")
		versionPath := path
		var args []string
		if script, ok := windowsMiddlewareScripts[base]; ok {
			if resolved, err := localLaunchPath(path); err != nil || !isBatchScript(resolved) || !isSafeBatchText(path) || !isSafeBatchText(resolved) {
				return
			}
			product = script
			versionPath = "" // FileVersionInfo only applies to native executable resources.
			args = windowsScriptArgs(base, path)
		}
		if base == "redis-server.exe" {
			for _, name := range []string{"redis.conf", "redis.windows.conf"} {
				if config, err := os.Stat(filepath.Join(filepath.Dir(path), name)); err == nil && config.Mode().IsRegular() {
					args = []string{name}
					break
				}
			}
		}
		if product.kind == "" {
			return
		}
		instance := Instance{Name: product.name, Kind: product.kind, Mode: ModeExecutable, Executable: path, WorkDir: filepath.Dir(path), Args: args,
			State: executableStateName(path, runningImages)}
		if versionPath == "" {
			instance.Version = windowsPathVersion(path)
		}
		candidates = append(candidates, windowsDetection{
			instance: instance,
			binary:   path, versionPath: versionPath,
		})
	}
	layouts := []struct {
		root, childPrefix string
		binaries          []string
	}{
		{"", "mariadb ", []string{"mariadbd.exe", "mysqld.exe"}},
		{"MySQL", "", []string{"mysqld.exe"}},
		{"PostgreSQL", "", []string{"postgres.exe"}},
		{`MongoDB\Server`, "", []string{"mongod.exe"}},
		{"", "elasticsearch-", []string{"elasticsearch.bat"}},
		{`Elastic\Elasticsearch`, "", []string{"elasticsearch.bat"}},
	}
	for _, root := range programFiles {
		if ctx.Err() != nil {
			break
		}
		if !isFixedDrivePath(root) {
			continue
		}
		probe(filepath.Join(root, "Redis", "redis-server.exe"))
		probe(filepath.Join(root, "Memurai", "memurai.exe"))
		probe(filepath.Join(root, "Elasticsearch", "bin", "elasticsearch.bat"))
		probe(filepath.Join(root, "Elastic", "Elasticsearch", "bin", "elasticsearch.bat"))
		probe(filepath.Join(root, "MariaDB", "bin", "mariadbd.exe"))
		probe(filepath.Join(root, "MariaDB", "bin", "mysqld.exe"))
		for _, layout := range layouts {
			if ctx.Err() != nil {
				break
			}
			installRoot := filepath.Join(root, layout.root)
			entries, err := os.ReadDir(installRoot)
			if err != nil && !skippableExecutableProbe(err) {
				scanErr = errors.Join(scanErr, fmt.Errorf("检查中间件安装目录失败：%w", err))
			}
			for _, entry := range entries {
				if ctx.Err() != nil {
					break
				}
				if !entry.IsDir() || !strings.HasPrefix(strings.ToLower(entry.Name()), layout.childPrefix) {
					continue
				}
				for _, binary := range layout.binaries {
					probe(filepath.Join(installRoot, entry.Name(), "bin", binary))
				}
			}
		}
	}

	binaryNames := make([]string, 0, len(windowsMiddlewareExecutables)+1)
	binaryNames = append(binaryNames, "elasticsearch.bat")
	for name := range windowsMiddlewareExecutables {
		binaryNames = append(binaryNames, name)
	}
	sort.Strings(binaryNames)
	seenDirs := make(map[string]bool, len(pathDirs))
	for _, dir := range pathDirs {
		if ctx.Err() != nil {
			break
		}
		if !isFixedDrivePath(dir) {
			continue
		}
		dir = filepath.Clean(dir)
		dirKey := strings.ToLower(dir)
		if seenDirs[dirKey] {
			continue
		}
		seenDirs[dirKey] = true
		info, err := os.Stat(dir)
		if err != nil {
			if !skippableExecutableProbe(err) {
				scanErr = errors.Join(scanErr, fmt.Errorf("检查中间件目录失败：%w", err))
			}
			continue
		}
		if !info.IsDir() {
			continue
		}
		for _, name := range binaryNames {
			probe(filepath.Join(dir, name))
		}
	}
	scanCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	scanWindowsInstallTrees(scanCtx, scanRoots, probe)
	return candidates, scanErr
}

func windowsScriptArgs(script, path string) []string {
	dir := filepath.Dir(path)
	switch script {
	case "emqx.cmd", "emqx.bat":
		return []string{"console"}
	case "kafka-server-start.bat":
		return windowsConfigArgs(filepath.Join(dir, "..", "..", "config", "server.properties"))
	case "zookeeper-server-start.bat":
		return windowsConfigArgs(filepath.Join(dir, "..", "..", "config", "zookeeper.properties"))
	}
	return nil
}

func windowsConfigArgs(path string) []string {
	path = filepath.Clean(path)
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return []string{path}
	}
	return nil
}

var windowsVersionPattern = regexp.MustCompile(`\d+(?:\.\d+){1,2}`)

// windowsVersionToken extracts a version such as 5.3.2 from a service display
// name or install directory. Components above 99 are rejected so addresses
// such as 127.0.0.1 are not reported as versions.
func windowsVersionToken(text string) string {
	for _, loc := range windowsVersionPattern.FindAllStringIndex(text, -1) {
		if loc[1] < len(text) && (text[loc[1]] == '.' || (text[loc[1]] >= '0' && text[loc[1]] <= '9')) {
			continue
		}
		valid := true
		for _, part := range strings.Split(text[loc[0]:loc[1]], ".") {
			value, err := strconv.Atoi(part)
			if err != nil || value > 99 {
				valid = false
				break
			}
		}
		if valid {
			return text[loc[0]:loc[1]]
		}
	}
	return ""
}

func windowsPathVersion(path string) string {
	if version := windowsVersionToken(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))); version != "" {
		return version
	}
	dir := filepath.Dir(path)
	for i := 0; i < 3; i++ {
		if version := windowsVersionToken(filepath.Base(dir)); version != "" {
			return version
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

var windowsScanSignatures = func() []string {
	names := make([]string, 0, len(windowsMiddlewareScripts)+4)
	for name := range windowsMiddlewareScripts {
		names = append(names, name)
	}
	names = append(names, "redis-server.exe", "memurai.exe", "mongod.exe", "minio.exe")
	sort.Strings(names)
	return names
}()

func scanWindowsInstallTrees(ctx context.Context, roots []string, probe func(string)) {
	for _, root := range roots {
		if ctx.Err() != nil {
			return
		}
		scanWindowsInstallTree(ctx, root, 0, false, probe)
	}
}

var windowsScanSignatureSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(windowsScanSignatures))
	for _, s := range windowsScanSignatures {
		m[strings.ToLower(s)] = struct{}{}
	}
	return m
}()

// scanWindowsInstallTree finds portable middleware layouts outside the standard
// install locations. It reads at most four levels, probes only relevant
// directories, and stops at the caller's deadline, so a full drive does not
// turn detection into an unbounded file-system walk.
func scanWindowsInstallTree(ctx context.Context, dir string, depth int, relevant bool, probe func(string)) {
	if ctx.Err() != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	checkSignatures := relevant || depth <= 1
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		name := entry.Name()
		if !entry.IsDir() {
			if checkSignatures {
				if _, ok := windowsScanSignatureSet[strings.ToLower(name)]; ok {
					probe(filepath.Join(dir, name))
				}
			}
			continue
		}
		if depth >= 4 || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if windowsSkipScanDirectory(name, depth) {
			continue
		}
		childRelevant := relevant || windowsMiddlewareNameRelevant(name)
		if depth >= 2 && !childRelevant {
			continue
		}
		scanWindowsInstallTree(ctx, filepath.Join(dir, name), depth+1, childRelevant, probe)
	}
}

func windowsSkipScanDirectory(name string, depth int) bool {
	switch strings.ToLower(name) {
	case "windows", "$recycle.bin", "system volume information", "recovery", "perflogs", "winsxs":
		// Skip the operating-system trees at the drive root only. Product
		// layouts commonly contain a bin\windows directory.
		return depth <= 1
	case "node_modules", ".git", ".svn", ".hg", "appdata", "temp", "tmp", "package cache":
		return true
	}
	return false
}

func windowsFixedDriveRoots() []string {
	drives, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var roots []string
	for i := 0; i < 26; i++ {
		if drives&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		if isFixedDrivePath(root) {
			roots = append(roots, root)
		}
	}
	return roots
}

func windowsDetectionBinaryKey(candidate windowsDetection) string {
	binary := strings.ToLower(candidate.binary)
	switch candidate.instance.Kind {
	case "postgresql":
		if filepath.Base(binary) == "pg_ctl.exe" {
			return filepath.Join(filepath.Dir(binary), "postgres.exe")
		}
	case "mariadb":
		if filepath.Base(binary) == "mysqld.exe" {
			return filepath.Join(filepath.Dir(binary), "mariadbd.exe")
		}
	}
	return binary
}

func mergeWindowsDetections(services, executables []windowsDetection) []windowsDetection {
	managedBinaries := make(map[string]bool)
	// targetOwner 记录服务包装器真正运行的入口，指向同一程序的可执行候选并入服务项。
	targetOwner := make(map[string]int)
	for index := range services {
		for _, target := range services[index].targets {
			targetOwner[strings.ToLower(filepath.Clean(target))] = index
		}
	}
	byIdentity := make(map[string]windowsDetection)
	add := func(candidate windowsDetection, mode, key string) {
		identity := mode + "\x00" + strings.ToLower(key)
		sum := sha256.Sum256([]byte(identity))
		candidate.instance.ID = fmt.Sprintf("detected-%s-%x", candidate.instance.Kind, sum[:12])
		if existing, ok := byIdentity[identity]; !ok || candidate.binary < existing.binary ||
			(candidate.binary == existing.binary && (candidate.instance.Service < existing.instance.Service ||
				candidate.instance.Service == existing.instance.Service && candidate.instance.Name < existing.instance.Name)) {
			byIdentity[identity] = candidate
		}
	}
	for _, service := range services {
		managedBinaries[strings.ToLower(service.binary)] = true
		managedBinaries[windowsDetectionBinaryKey(service)] = true
	}
	// 先合并可执行候选，再登记服务，避免服务副本早于入口信息写入。
	for _, executable := range executables {
		key := windowsDetectionBinaryKey(executable)
		if owner, ok := targetOwner[strings.ToLower(filepath.Clean(executable.binary))]; ok {
			if services[owner].instance.Entry == "" {
				services[owner].instance.Entry = executable.instance.Executable
			}
			continue
		}
		if !managedBinaries[strings.ToLower(executable.binary)] && !managedBinaries[key] {
			add(executable, ModeExecutable, key)
		}
	}
	for _, service := range services {
		add(service, ModeService, service.instance.Service)
	}
	results := make([]windowsDetection, 0, len(byIdentity))
	for _, candidate := range byIdentity {
		results = append(results, candidate)
	}
	sort.Slice(results, func(i, j int) bool { return results[i].instance.ID < results[j].instance.ID })
	return results
}

func windowsExecutableVersion(path string) string {
	if !isFixedDrivePath(path) {
		return ""
	}
	var ignored windows.Handle
	size, err := windows.GetFileVersionInfoSize(path, &ignored)
	if err != nil || size == 0 {
		return ""
	}
	buf := make([]byte, size)
	if err := windows.GetFileVersionInfo(path, 0, size, unsafe.Pointer(&buf[0])); err != nil {
		return ""
	}
	var info *windows.VS_FIXEDFILEINFO
	var infoSize uint32
	if err := windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\`, unsafe.Pointer(&info), &infoSize); err != nil ||
		info == nil || uintptr(infoSize) < unsafe.Sizeof(*info) || info.Signature != 0xFEEF04BD {
		return ""
	}
	if info.FileVersionMS == 0 && info.FileVersionLS == 0 {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d.%d", info.FileVersionMS>>16, info.FileVersionMS&0xffff, info.FileVersionLS>>16, info.FileVersionLS&0xffff)
}

const maxWrapperConfigSize = 1 << 20

type windowsWrapperConfig struct {
	Executable       string `xml:"executable"`
	Arguments        string `xml:"arguments"`
	WorkingDirectory string `xml:"workingdirectory"`
}

// serviceEntryTargets resolves the program a service actually runs. Wrapper
// services point at a launcher binary; their sibling XML names the real entry.
func serviceEntryTargets(binary string) []string {
	if binary == "" {
		return nil
	}
	seen := make(map[string]bool)
	var targets []string
	add := func(path string) {
		if path == "" {
			return
		}
		clean := filepath.Clean(path)
		if !filepath.IsAbs(clean) {
			return
		}
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		seen[key] = true
		targets = append(targets, clean)
	}
	add(binary)
	data, err := readWrapperConfig(strings.TrimSuffix(binary, filepath.Ext(binary)) + ".xml")
	if err != nil {
		return targets
	}
	var config windowsWrapperConfig
	if xml.Unmarshal(data, &config) != nil {
		return targets
	}
	workDir := expandWindowsValue(config.WorkingDirectory)
	add(resolveWindowsPath(expandWindowsValue(config.Executable), workDir))
	for _, arg := range windowsEntryArguments(config.Arguments) {
		add(resolveWindowsPath(arg, workDir))
	}
	return targets
}

// ServiceTargets resolves the program entries of a named Windows service.
// Registration uses the same resolution as detection, so a wrapper service and
// the program it starts are never registered or shown as two installations.
func ServiceTargets(ctx context.Context, service string) ([]string, error) {
	name := strings.TrimSpace(service)
	if name == "" {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	handle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, fmt.Errorf("无法打开 Windows 服务清单：%w", err)
	}
	defer windows.CloseServiceHandle(handle)
	ptr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, fmt.Errorf("服务名无效：%w", err)
	}
	command, err := detectWindowsServiceCommand(handle, ptr)
	if err != nil {
		return nil, err
	}
	return serviceCommandTargets(command), nil
}

// serviceCommandTargets resolves entry paths from an SCM command line. Quoted
// wrapper paths and %VAR% placeholders appear in real service registrations.
func serviceCommandTargets(command string) []string {
	if strings.Contains(command, "%") {
		if expanded, err := registry.ExpandString(command); err == nil {
			command = expanded
		}
	}
	args, err := windows.DecomposeCommandLine(command)
	if err != nil || len(args) == 0 || !filepath.IsAbs(args[0]) {
		return nil
	}
	return serviceEntryTargets(filepath.Clean(args[0]))
}

func readWrapperConfig(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() > maxWrapperConfigSize {
		return nil, errors.New("服务包装配置缺失或过大")
	}
	return io.ReadAll(io.LimitReader(file, maxWrapperConfigSize+1))
}

func expandWindowsValue(value string) string {
	value = strings.TrimSpace(strings.Trim(value, `"`))
	if value == "" {
		return ""
	}
	if expanded, err := registry.ExpandString(value); err == nil {
		return expanded
	}
	return value
}

func resolveWindowsPath(value, workDir string) string {
	if value == "" {
		return ""
	}
	clean := filepath.Clean(value)
	if !filepath.IsAbs(clean) && workDir != "" {
		clean = filepath.Join(workDir, clean)
	}
	return clean
}

var windowsEntryPattern = regexp.MustCompile(`(?i)[a-z]:\\[^"\s]*?\.(?:exe|bat|cmd|ps1)`)

// windowsEntryArguments extracts program entries from a wrapper command line.
// Each decomposed argument is inspected on its own so two unquoted paths are
// not merged into one pseudo path; quoted tokens may still hold a script and
// its own arguments, so paths inside them are matched separately.
func windowsEntryArguments(arguments string) []string {
	args, err := windows.DecomposeCommandLine(strings.TrimSpace(arguments))
	if err != nil {
		return nil
	}
	var entries []string
	for _, arg := range args {
		value := strings.Trim(arg, `"`)
		switch strings.ToLower(filepath.Ext(value)) {
		case ".exe", ".bat", ".cmd", ".ps1":
			if filepath.IsAbs(value) {
				entries = append(entries, value)
				continue
			}
		}
		entries = append(entries, windowsEntryPattern.FindAllString(value, -1)...)
	}
	return entries
}

// markUnregisteredExecutables flags system-wide installs (Program Files) that
// have no Windows service, so the list can suggest registering one.
func markUnregisteredExecutables(instances []Instance, roots []string) {
	normalized := make([]string, 0, len(roots))
	for _, root := range roots {
		if root == "" {
			continue
		}
		normalized = append(normalized, strings.ToLower(filepath.Clean(root))+string(filepath.Separator))
	}
	if len(normalized) == 0 {
		return
	}
	for index := range instances {
		if instances[index].Mode != ModeExecutable || instances[index].Executable == "" {
			continue
		}
		path := strings.ToLower(filepath.Clean(instances[index].Executable))
		for _, root := range normalized {
			if strings.HasPrefix(path, root) {
				instances[index].UnregisteredService = true
				break
			}
		}
	}
}

func serviceStateName(state uint32) string {
	switch state {
	case windows.SERVICE_RUNNING:
		return "running"
	case windows.SERVICE_STOPPED:
		return "stopped"
	}
	return "unknown"
}

// executableStateName reports whether a matching image is running. Launcher
// scripts start a host process, so their state stays unknown here.
func executableStateName(path string, running map[string]bool) string {
	if !strings.EqualFold(filepath.Ext(path), ".exe") {
		return "unknown"
	}
	if running[strings.ToLower(filepath.Clean(path))] {
		return "running"
	}
	return "stopped"
}

// processImagePath retries with a larger buffer so long-path images are not
// silently reported as stopped. Windows paths fit in 32767 UTF-16 units.
func processImagePath(process windows.Handle) (string, bool) {
	for size := uint32(windows.MAX_PATH); size <= 1<<16; size *= 2 {
		buffer := make([]uint16, size)
		length := size
		err := windows.QueryFullProcessImageName(process, 0, &buffer[0], &length)
		if err == nil {
			return windows.UTF16ToString(buffer[:length]), true
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return "", false
		}
	}
	return "", false
}

// runningProcessImages collects the image paths of running processes. Access
// to elevated processes may be denied; those processes are simply not visible.
func runningProcessImages(ctx context.Context) map[string]bool {
	images := make(map[string]bool)
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return images
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if ctx.Err() != nil {
			break
		}
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if err != nil {
			continue
		}
		if image, ok := processImagePath(process); ok {
			images[strings.ToLower(filepath.Clean(image))] = true
		}
		windows.CloseHandle(process)
	}
	return images
}
