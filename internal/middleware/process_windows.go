package middleware

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The job handle is the sole authority for executable lifecycle operations.
// PID lists are informational and never used to open or terminate processes.
type processJob struct {
	handle  windows.Handle
	rootPID uint32
}

// PROC_THREAD_ATTRIBUTE_JOB_LIST (Windows 10+) puts the new process in its
// job atomically, before it gets a chance to start workers or spawn children.
const jobListAttribute = 0x0002000d

var (
	kernel32            = windows.NewLazySystemDLL("kernel32.dll")
	setJobInformation   = kernel32.NewProc("SetInformationJobObject")
	queryJobInformation = kernel32.NewProc("QueryInformationJobObject")
)

func (j *processJob) start(ctx context.Context, i Instance) error {
	pids, err := j.pids()
	if err != nil || len(pids) != 0 {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create process job: %w", err)
	}
	defer func() {
		if j.handle != h {
			_ = windows.CloseHandle(h)
		}
	}()
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	// LazyProc.Call keeps pointer arguments live for this synchronous ABI call.
	if ok, _, err := setJobInformation.Call(uintptr(h), windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits)); ok == 0 {
		return fmt.Errorf("configure process job: %w", err)
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fmt.Errorf("allocate process attributes: %w", err)
	}
	defer attrs.Delete()
	job := h
	if err := attrs.Update(jobListAttribute, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil {
		return fmt.Errorf("configure atomic job assignment: %w", err)
	}
	appPath, workPath, err := nativeLaunchPaths(i)
	if err != nil {
		return err
	}
	var commandLine string
	if isBatchScript(i.Executable) {
		script := appPath
		systemDir, err := windows.GetSystemDirectory()
		if err != nil {
			return fmt.Errorf("locate Windows system command processor: %w", err)
		}
		appPath = filepath.Join(systemDir, "cmd.exe")
		commandLine, err = batchCommandLine(appPath, script, i.Args)
		if err != nil {
			return err
		}
	} else {
		commandLine = windows.ComposeCommandLine(append([]string{i.Executable}, i.Args...))
	}
	app, err := windows.UTF16PtrFromString(appPath)
	if err != nil {
		return err
	}
	line, err := windows.UTF16FromString(commandLine)
	if err != nil {
		return err
	}
	workDir, err := windows.UTF16PtrFromString(workPath)
	if err != nil {
		return err
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var info windows.ProcessInformation
	if err := ctx.Err(); err != nil {
		return err
	}
	err = windows.CreateProcess(app, &line[0], nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_NO_WINDOW, nil, workDir, &startup.StartupInfo, &info)
	runtime.KeepAlive(attrs)
	if err != nil {
		return fmt.Errorf("start executable in process job: %w", err)
	}
	j.handle, j.rootPID = h, info.ProcessId
	_ = windows.CloseHandle(info.Thread)
	_ = windows.CloseHandle(info.Process)
	return nil
}

func (j *processJob) pids() ([]uint32, error) {
	if j.handle == 0 {
		return nil, nil
	}
	const headerSize = 8 // two DWORDs before ULONG_PTR ProcessIdList[]
	pointerSize := int(unsafe.Sizeof(uintptr(0)))
	for slots := 16; slots <= 1<<16; slots *= 2 {
		buf := make([]uintptr, headerSize/pointerSize+slots)
		ok, _, err := queryJobInformation.Call(uintptr(j.handle), windows.JobObjectBasicProcessIdList,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*pointerSize), 0)
		if ok == 0 {
			if errors.Is(err, windows.ERROR_MORE_DATA) || errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
				continue
			}
			return nil, fmt.Errorf("query owned process tree: %w", err)
		}
		header := (*[2]uint32)(unsafe.Pointer(&buf[0]))
		assigned, listed := header[0], header[1]
		if assigned > listed || listed > uint32(slots) {
			continue
		}
		if listed == 0 {
			if err := windows.CloseHandle(j.handle); err != nil {
				return nil, fmt.Errorf("close empty process job: %w", err)
			}
			j.handle, j.rootPID = 0, 0
			return nil, nil
		}
		pids := make([]uint32, 0, listed)
		for _, pid := range buf[headerSize/pointerSize : headerSize/pointerSize+int(listed)] {
			if pid != 0 {
				pids = append(pids, uint32(pid))
			}
		}
		slices.Sort(pids)
		return pids, nil
	}
	return nil, errors.New("owned process tree exceeded the PID snapshot limit")
}

func (j *processJob) stop(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if j.handle == 0 {
		return nil
	}
	if err := windows.TerminateJobObject(j.handle, 1); err != nil {
		return fmt.Errorf("terminate owned process tree: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		pids, err := j.pids()
		if err != nil || len(pids) == 0 {
			return err
		}
		if err := waitTransition(ctx); err != nil {
			return fmt.Errorf("wait for owned process tree to exit: %w", err)
		}
	}
}

func waitTransition(ctx context.Context) error {
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
