package middleware

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openServiceHandle(ctx context.Context, name string, access uint32) (windows.Handle, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return 0, fmt.Errorf("连接本地服务控制器失败：%w", err)
	}
	defer windows.CloseServiceHandle(scm)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	svc, err := windows.OpenService(scm, n, access)
	if err != nil {
		return 0, fmt.Errorf("打开服务「%s」失败：%w", name, err)
	}
	return svc, nil
}

func queryServiceHandle(ctx context.Context, h windows.Handle) (windows.SERVICE_STATUS_PROCESS, error) {
	var ss windows.SERVICE_STATUS_PROCESS
	if err := ctx.Err(); err != nil {
		return ss, err
	}
	var needed uint32
	if err := windows.QueryServiceStatusEx(h, windows.SC_STATUS_PROCESS_INFO,
		(*byte)(unsafe.Pointer(&ss)), uint32(unsafe.Sizeof(ss)), &needed); err != nil {
		return ss, fmt.Errorf("读取服务状态失败：%w", err)
	}
	if ss.ServiceType&windows.SERVICE_WIN32 == 0 {
		return ss, errors.New("服务项不是 Win32 服务")
	}
	return ss, ctx.Err()
}

func readService(ctx context.Context, name string) (windows.SERVICE_STATUS_PROCESS, error) {
	h, err := openServiceHandle(ctx, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return windows.SERVICE_STATUS_PROCESS{}, err
	}
	defer windows.CloseServiceHandle(h)
	return queryServiceHandle(ctx, h)
}

// serviceStateText 用于面向用户的提示，serviceState 保留给状态字段。
func serviceStateText(state uint32) string {
	switch state {
	case windows.SERVICE_STOPPED:
		return "已停止"
	case windows.SERVICE_START_PENDING:
		return "正在启动"
	case windows.SERVICE_STOP_PENDING:
		return "正在停止"
	case windows.SERVICE_RUNNING:
		return "运行中"
	case windows.SERVICE_CONTINUE_PENDING:
		return "正在恢复"
	case windows.SERVICE_PAUSE_PENDING:
		return "正在暂停"
	case windows.SERVICE_PAUSED:
		return "已暂停"
	default:
		return "状态未知"
	}
}

func serviceState(state uint32) string {
	switch state {
	case windows.SERVICE_STOPPED:
		return "stopped"
	case windows.SERVICE_START_PENDING:
		return "startPending"
	case windows.SERVICE_STOP_PENDING:
		return "stopPending"
	case windows.SERVICE_RUNNING:
		return "running"
	case windows.SERVICE_CONTINUE_PENDING:
		return "continuePending"
	case windows.SERVICE_PAUSE_PENDING:
		return "pausePending"
	case windows.SERVICE_PAUSED:
		return "paused"
	default:
		return "unknown"
	}
}

type serviceReader func(context.Context, string) (windows.SERVICE_STATUS_PROCESS, error)

func exclusiveServicePID(ss windows.SERVICE_STATUS_PROCESS) uint32 {
	if ss.CurrentState != windows.SERVICE_RUNNING ||
		ss.ServiceType&windows.SERVICE_WIN32 != windows.SERVICE_WIN32_OWN_PROCESS {
		return 0
	}
	return ss.ProcessId
}

func serviceStatusIdentity(ctx context.Context, i Instance, query serviceReader) (Status, listenerIdentity, error) {
	s := initialStatus(i.ID)
	ss, err := query(ctx, i.Service)
	if err != nil {
		return s, listenerIdentity{}, err
	}
	s.State = serviceState(ss.CurrentState)
	s.Running = ss.CurrentState == windows.SERVICE_RUNNING
	// SCM does not guarantee ProcessId in start/stop pending or stopped states.
	switch ss.CurrentState {
	case windows.SERVICE_RUNNING, windows.SERVICE_PAUSED, windows.SERVICE_CONTINUE_PENDING, windows.SERVICE_PAUSE_PENDING:
		s.PID = ss.ProcessId
	}
	if exclusiveServicePID(ss) == 0 {
		s.Health = "unavailable"
		return s, listenerIdentity{}, nil
	}
	return s, listenerIdentity{pids: []uint32{s.PID}, service: i.Service}, nil
}

func controlService(ctx context.Context, name, action string) error {
	access := uint32(windows.SERVICE_QUERY_STATUS)
	if action == "start" || action == "restart" {
		access |= windows.SERVICE_START
	}
	if action == "stop" || action == "restart" {
		access |= windows.SERVICE_STOP
	}
	// 停止或启动可能包含应用自身的收尾（如数据库刷盘），30 秒会误报超时；
	// 上层已按整体预算限制等待，这里只防止无界等待。
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	h, err := openServiceHandle(ctx, name, access)
	if err != nil {
		return err
	}
	defer windows.CloseServiceHandle(h)
	if action == "stop" || action == "restart" {
		if err := transitionService(ctx, h, windows.SERVICE_STOPPED); err != nil {
			return fmt.Errorf("停止服务「%s」失败：%w", name, err)
		}
	}
	if action == "start" || action == "restart" {
		if err := transitionService(ctx, h, windows.SERVICE_RUNNING); err != nil {
			return fmt.Errorf("启动服务「%s」失败：%w", name, err)
		}
	}
	return nil
}

func transitionService(ctx context.Context, h windows.Handle, desired uint32) error {
	issued := false
	for {
		ss, err := queryServiceHandle(ctx, h)
		if err != nil {
			return err
		}
		if ss.CurrentState == desired {
			return nil
		}
		switch ss.CurrentState {
		case windows.SERVICE_START_PENDING, windows.SERVICE_STOP_PENDING, windows.SERVICE_CONTINUE_PENDING, windows.SERVICE_PAUSE_PENDING:
			// Wait for an in-flight operation before taking further action.
		case windows.SERVICE_STOPPED, windows.SERVICE_RUNNING, windows.SERVICE_PAUSED:
			if issued {
				return fmt.Errorf("服务未进入目标状态（当前：%s，Win32 退出码 %d，服务退出码 %d）", serviceStateText(ss.CurrentState), ss.Win32ExitCode, ss.ServiceSpecificExitCode)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if desired == windows.SERVICE_RUNNING {
				if ss.CurrentState == windows.SERVICE_PAUSED {
					return errors.New("服务已暂停，需要恢复或重启")
				}
				err = windows.StartService(h, 0, nil)
				if errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
					err = nil
				}
			} else {
				var status windows.SERVICE_STATUS
				err = windows.ControlService(h, windows.SERVICE_CONTROL_STOP, &status)
				if errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
					err = nil
				}
			}
			if err != nil {
				return err
			}
			issued = true
		default:
			return fmt.Errorf("服务状态异常（%d）", ss.CurrentState)
		}
		if err := waitTransition(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("等待服务进入%s状态超时（当前：%s）", serviceStateText(desired), serviceStateText(ss.CurrentState))
			}
			return fmt.Errorf("等待服务进入%s状态失败：%w", serviceStateText(desired), err)
		}
	}
}
