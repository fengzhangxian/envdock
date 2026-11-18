package middleware

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	services, serviceErr := detectWindowsServices(ctx)
	programFiles := []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramW6432")}
	executables, exeErr := detectWindowsExecutables(ctx, programFiles, filepath.SplitList(os.Getenv("PATH")))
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
	return instances, errors.Join(serviceErr, exeErr, ctx.Err())
}

type windowsDetection struct {
	instance Instance
	// The service command is just detection evidence, not a command to run.
	binary      string
	versionPath string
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
	"nginx.exe":        {"nginx", "NGINX"},
	"httpd.exe":        {"apache", "Apache HTTP Server"},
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
		expanded, err := registry.ExpandString(command)
		if err != nil {
			return windowsDetection{}, false
		}
		command = expanded
	}
	args, err := windows.DecomposeCommandLine(strings.TrimLeft(command, " \t"))
	if err != nil || len(args) == 0 || !filepath.IsAbs(args[0]) {
		// Never infer which executable SCM would choose for an ambiguous or
		// relative command line, or use arguments as recognition evidence.
		return windowsDetection{}, false
	}
	binary := filepath.Clean(args[0])
	product := windowsMiddlewareExecutable(binary, name)
	versionPath := binary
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
	if product.kind == "" {
		return windowsDetection{}, false
	}
	if displayName == "" {
		displayName = name
	}
	return windowsDetection{
		instance:    Instance{Name: displayName, Kind: product.kind, Mode: ModeService, Service: name},
		binary:      binary,
		versionPath: versionPath,
	}, true
}

func detectWindowsServices(ctx context.Context) ([]windowsDetection, error) {
	handle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_ENUMERATE_SERVICE|windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, fmt.Errorf("open Windows service inventory: %w", err)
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
			enumErr = fmt.Errorf("enumerate Windows services: %w", err)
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
				if !errors.Is(queryErr, windows.ERROR_SERVICE_DOES_NOT_EXIST) && !errors.Is(queryErr, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
					failed++
					if firstQueryErr == nil {
						firstQueryErr = fmt.Errorf("%s: %w", name, queryErr)
					}
				}
				continue
			}
			candidate, ok := detectWindowsService(name, windows.UTF16PtrToString(entry.DisplayName), command)
			if ok {
				candidates = append(candidates, candidate)
			}
		}
		if err == nil {
			break
		}
		if count == 0 || resume == previous {
			enumErr = fmt.Errorf("enumerate Windows services without progress: %w", err)
			break
		}
	}
	if failed != 0 {
		enumErr = errors.Join(enumErr, fmt.Errorf("could not read configuration for %d Windows services (first: %w)", failed, firstQueryErr))
	}
	return candidates, enumErr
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

// No current-directory, UNC or mapped network drive probes. PATH is an
// inventory hint only; the returned executable must be explicitly registered.
func detectWindowsExecutables(ctx context.Context, programFiles, pathDirs []string) ([]windowsDetection, error) {
	var candidates []windowsDetection
	var scanErr error
	seen := make(map[string]bool)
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
			if !errors.Is(err, os.ErrNotExist) {
				scanErr = errors.Join(scanErr, fmt.Errorf("inspect middleware binary: %w", err))
			}
			return
		}
		if info.Mode().IsRegular() {
			product := windowsMiddlewareExecutable(path, "")
			versionPath := path
			if strings.EqualFold(filepath.Base(path), "elasticsearch.bat") {
				if resolved, err := localLaunchPath(path); err != nil || !isBatchScript(resolved) || !isSafeBatchText(path) || !isSafeBatchText(resolved) {
					return
				}
				product = windowsMiddlewareProduct{"elasticsearch", "Elasticsearch"}
				versionPath = "" // FileVersionInfo only applies to native executable resources.
			}
			candidates = append(candidates, windowsDetection{
				instance: Instance{Name: product.name, Kind: product.kind, Mode: ModeExecutable, Executable: path, WorkDir: filepath.Dir(path)},
				binary:   path, versionPath: versionPath,
			})
		}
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
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				scanErr = errors.Join(scanErr, fmt.Errorf("inspect middleware install directory: %w", err))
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
	for _, dir := range pathDirs {
		if ctx.Err() != nil {
			break
		}
		if !isFixedDrivePath(dir) {
			continue
		}
		for _, name := range binaryNames {
			probe(filepath.Join(dir, name))
		}
	}
	return candidates, scanErr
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
		add(service, ModeService, service.instance.Service)
	}
	for _, executable := range executables {
		key := windowsDetectionBinaryKey(executable)
		if !managedBinaries[strings.ToLower(executable.binary)] && !managedBinaries[key] {
			add(executable, ModeExecutable, key)
		}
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
