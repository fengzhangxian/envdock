package winsys

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const sigdnDesktopAbsoluteParsing = uint32(0x80028000)

var (
	// FOLDERID_ControlPanelFolder: {82A74AEB-AEB4-465C-A014-D097EE346D63}
	folderIDControlPanelFolder = windows.GUID{
		Data1: 0x82A74AEB,
		Data2: 0xAEB4,
		Data3: 0x465C,
		Data4: [8]byte{0xA0, 0x14, 0xD0, 0x97, 0xEE, 0x34, 0x6D, 0x63},
	}
)

const windowsSettingsAppIconTarget = `shell:AppsFolder\windows.immersivecontrolpanel_cw5n1h2txyewy!microsoft.windows.immersivecontrolpanel`

type discoveredAppEntry struct {
	app       InstalledApp
	dedupeKey string
}

type controlPanelMeta struct {
	keywords   string
	dedupeTool string // optional System32 file name (e.g. "devmgmt.msc") for cross-source deduplication
}

// Well-known Windows Control Panel applet CLSIDs enriched with English/Chinese
// keywords and classic command aliases so users can search by localized name,
// pinyin, English name, or .cpl/.msc command.
var controlPanelCLSIDMeta = map[string]controlPanelMeta{
	"{7B81BE6A-CE2B-4676-A29E-EB907A5126C5}": {
		keywords:   "Programs and Features appwiz.cpl uninstall software 卸载程序 添加或删除程序 应用和功能",
		dedupeTool: "appwiz.cpl",
	},
	"{74246BFC-4C96-11D0-ABEF-0020AF6B0B7A}": {
		keywords:   "Device Manager devmgmt.msc hardware driver 硬件 驱动程序 设备管理器",
		dedupeTool: "devmgmt.msc",
	},
	"{025A5937-A6BE-4686-A844-36FE4BEC8B6D}": {
		keywords:   "Power Options powercfg.cpl battery sleep hibernate 电源计划 电池 睡眠 休眠",
		dedupeTool: "powercfg.cpl",
	},
	"{8E908FC9-BECC-40F6-915B-F4CA0E70D03D}": {
		keywords: "Network and Sharing Center network internet lan wifi 网络 共享 适配器",
	},
	"{F2DDFC82-8F12-4CDD-B7DC-D4FE1425AA4D}": {
		keywords:   "Sound mmsys.cpl audio speaker microphone volume 声音 音频 音量 扬声器 麦克风",
		dedupeTool: "mmsys.cpl",
	},
	"{4026492F-2F69-46B8-B9BF-5654FC07E423}": {
		keywords:   "Windows Defender Firewall firewall.cpl security 防火墙 安全 端口入站出站",
		dedupeTool: "firewall.cpl",
	},
	"{1206F5F1-0569-412C-8FEC-3204630DFB70}": {
		keywords: "Credential Manager password vault 凭据 密码 凭据管理器",
	},
	"{A3DD4F92-658A-410F-84FD-6FBBBEF2FFFE}": {
		keywords:   "Internet Options inetcpl.cpl proxy ie network 代理 互联网选项 浏览器设置",
		dedupeTool: "inetcpl.cpl",
	},
	"{E2E7934B-DCE5-43C4-9576-7FE4F75E7480}": {
		keywords:   "Date and Time timedate.cpl clock timezone 日期 时间 时区",
		dedupeTool: "timedate.cpl",
	},
	"{62D8ED13-C9D0-4CE8-A914-47DD628FB1B0}": {
		keywords:   "Region intl.cpl locale format language 区域 地区 语言 格式",
		dedupeTool: "intl.cpl",
	},
	"{6C8EEC18-8D75-41B2-A177-8831D59D2D50}": {
		keywords:   "Mouse main.cpl pointer cursor 鼠标 指针 滚轮",
		dedupeTool: "main.cpl",
	},
	"{725BE8F7-668E-4C7B-8F90-46BDB0936430}": {
		keywords: "Keyboard 键盘 重复延迟",
	},
	"{60632754-C523-4B62-B45C-4172DA012619}": {
		keywords: "User Accounts 账户 用户帐户 密码 管理员",
	},
	"{BB06C0E4-D293-4F75-8A90-CB05B6477EEE}": {
		keywords: "System about computer specs 系统 电脑信息 硬件配置",
	},
	"{A8A91A66-3A7D-4424-8D24-04E180695C7A}": {
		keywords: "Devices and Printers printer bluetooth 设备 打印机 外设",
	},
	"{6DFD7C5C-2451-11D3-A299-00C04F8EF6AF}": {
		keywords: "File Explorer Options folder options hidden files 文件夹选项 扩展名 隐藏文件",
	},
	"{0DF44EAA-FF21-4412-828E-260A8728E7F1}": {
		keywords: "Taskbar and Navigation 任务栏 导航 托盘",
	},
	"{87D66A43-7B11-4A28-9811-C86EE395ACF7}": {
		keywords: "Indexing Options search index 索引 搜索索引",
	},
	"{D9EF8727-CAC2-4E60-809E-86F80A666C91}": {
		keywords: "BitLocker Drive Encryption encrypt 磁盘加密 加密",
	},
	"{B2C761C6-29BC-4F19-9251-E6195265BAF1}": {
		keywords: "Color Management icc profile 颜色 色彩管理 校色",
	},
	"{F942C606-0914-47AB-BE56-1321B8035096}": {
		keywords: "Storage Spaces raid disk 存储空间 存储池",
	},
	"{9FE63AFD-59CF-4419-9775-ABCC3849F861}": {
		keywords: "Recovery restore system 恢复 系统还原",
	},
	"{BB64F8A7-BEE7-4E1A-AB8D-7D8273F7FDB6}": {
		keywords: "Security and Maintenance action center 安全 维护",
	},
	"{17CD9488-1228-4B2F-88CE-4298E93E0966}": {
		keywords: "Default Programs file associations 默认程序 文件关联",
	},
	"{9C60DE1E-E5FC-40F4-A487-460851A8D915}": {
		keywords: "AutoPlay 自动播放",
	},
	"{D20EA4E1-3957-11D2-A40B-0C5020524153}": {
		keywords: "Windows Tools Administrative Tools 管理工具 系统工具",
	},
	"{D555645E-D4F8-4C29-A827-D93C859C4F2A}": {
		keywords: "Ease of Access Center accessibility 轻松使用 辅助功能",
	},
	"{C58C4893-3BE0-4B45-ABB5-A63E4B8C8651}": {
		keywords: "Troubleshooting 疑难解答 故障排查",
	},
	"{F6B6E965-E9B2-444B-9286-10C9152EDBC5}": {
		keywords: "File History backup 文件历史记录 备份",
	},
	"{B98A2BEA-7D42-4558-8BD1-832F41BAC6FD}": {
		keywords: "Backup and Restore 备份 还原",
	},
	"{9C73F5E5-7AE7-4E32-A8E8-8D23B85255BF}": {
		keywords: "Sync Center 同步中心 脱机文件",
	},
	"{40419485-C444-4567-851A-2DD7BFA1684D}": {
		keywords: "Phone and Modem telephon.cpl 电话 调制解调器",
	},
	"{BD84B380-8CA2-1069-AB1D-08000948F534}": {
		keywords: "Fonts 字体 字体管理",
	},
}

func windowsDirs() (winDir, sys32Dir, sysWOW64Dir string) {
	winDir = strings.TrimSpace(os.Getenv("WINDIR"))
	if winDir == "" {
		if d, err := windows.GetWindowsDirectory(); err == nil && d != "" {
			winDir = d
		} else {
			winDir = `C:\Windows`
		}
	}
	winDir = filepath.Clean(winDir)
	sys32Dir = filepath.Join(winDir, "System32")
	sysWOW64Dir = filepath.Join(winDir, "SysWOW64")
	return winDir, sys32Dir, sysWOW64Dir
}

// resolveKnownFolderPrefix resolves common KnownFolder GUID prefixes returned by
// shell:AppsFolder (System32, Windows, SysWOW64) into real filesystem paths so
// Start Menu shortcuts, AppsFolder items, and system tools deduplicate cleanly.
func resolveKnownFolderPrefix(parsing string) string {
	winDir, sys32Dir, sysWOW64Dir := windowsDirs()
	upper := strings.ToUpper(strings.TrimSpace(parsing))
	switch {
	case strings.HasPrefix(upper, `{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\`):
		return filepath.Clean(filepath.Join(sys32Dir, parsing[len(`{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\`):]))
	case strings.HasPrefix(upper, `{F38BF404-1D43-42F2-9305-67DE0B28FC23}\`):
		return filepath.Clean(filepath.Join(winDir, parsing[len(`{F38BF404-1D43-42F2-9305-67DE0B28FC23}\`):]))
	case strings.HasPrefix(upper, `{D65231B0-B2F1-4857-A4CE-A8E7C6EA7D27}\`):
		return filepath.Clean(filepath.Join(sysWOW64Dir, parsing[len(`{D65231B0-B2F1-4857-A4CE-A8E7C6EA7D27}\`):]))
	default:
		return ""
	}
}

// localizedShellDisplayName queries Windows Shell for the localized display name
// of a shortcut or shell item (honoring desktop.ini and MUI resources).
func localizedShellDisplayName(path string) string {
	wpath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	var itemPtr unsafe.Pointer
	r1, _, _ := procSHCreateItemFromParsingName.Call(
		uintptr(unsafe.Pointer(wpath)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItem)),
		uintptr(unsafe.Pointer(&itemPtr)),
	)
	if int32(r1) < 0 || itemPtr == nil {
		return ""
	}
	defer comRelease(itemPtr)
	name := strings.TrimSpace(shellItemDisplayName((*iShellItem)(itemPtr), sigdnNormalDisplay))
	// Strip .lnk suffix if Explorer's extension-display policy ever includes it.
	if strings.HasSuffix(strings.ToLower(name), ".lnk") {
		name = strings.TrimSpace(name[:len(name)-4])
	}
	return name
}

func extractControlPanelCLSID(absParse string) string {
	seg := absParse
	if idx := strings.LastIndexByte(absParse, '\\'); idx >= 0 {
		seg = absParse[idx+1:]
	}
	seg = strings.TrimPrefix(seg, "::")
	if !strings.HasPrefix(seg, "{") || !strings.HasSuffix(seg, "}") {
		return ""
	}
	return strings.ToUpper(seg)
}

// enumerateControlPanelApplets dynamically enumerates all Control Panel applets
// installed on this Windows machine (localized to the OS display language,
// including third-party CPL applets such as audio or graphics managers).
func enumerateControlPanelApplets() []discoveredAppEntry {
	var folderPtr unsafe.Pointer
	r1, _, _ := procSHGetKnownFolderItem.Call(
		uintptr(unsafe.Pointer(&folderIDControlPanelFolder)),
		0,
		0,
		uintptr(unsafe.Pointer(&iidIShellItem)),
		uintptr(unsafe.Pointer(&folderPtr)),
	)
	if int32(r1) < 0 || folderPtr == nil {
		return nil
	}
	defer comRelease(folderPtr)
	folder := (*iShellItem)(folderPtr)

	var enumPtr unsafe.Pointer
	r1, _, _ = syscall.SyscallN(
		folder.vtbl.bindToHandler,
		uintptr(folderPtr),
		0,
		uintptr(unsafe.Pointer(&bhidEnumItems)),
		uintptr(unsafe.Pointer(&iidIEnumShellItems)),
		uintptr(unsafe.Pointer(&enumPtr)),
	)
	if int32(r1) < 0 || enumPtr == nil {
		return nil
	}
	defer comRelease(enumPtr)
	enum := (*iEnumShellItems)(enumPtr)

	_, sys32Dir, _ := windowsDirs()
	var out []discoveredAppEntry
	for len(out) < 300 {
		var item *iShellItem
		var fetched uint32
		r1, _, _ := syscall.SyscallN(
			enum.vtbl.next,
			uintptr(enumPtr),
			1,
			uintptr(unsafe.Pointer(&item)),
			uintptr(unsafe.Pointer(&fetched)),
		)
		if int32(r1) != 0 || fetched == 0 || item == nil {
			break
		}
		name := strings.TrimSpace(shellItemDisplayName(item, sigdnNormalDisplay))
		absParse := strings.TrimSpace(shellItemDisplayName(item, sigdnDesktopAbsoluteParsing))
		comRelease(unsafe.Pointer(item))

		if name == "" || absParse == "" || isNoiseAppName(name) {
			continue
		}
		// Skip orphaned/unregistered Control Panel shell items whose display name
		// falls back to a raw CLSID parsing string (e.g. "::{26EE0668-...}").
		if strings.HasPrefix(name, "::") || strings.HasPrefix(name, "{") || strings.EqualFold(name, absParse) {
			continue
		}

		launch := absParse
		if strings.HasPrefix(absParse, "::") {
			launch = "shell:" + absParse
		}
		iconTarget := launch

		clsid := extractControlPanelCLSID(absParse)
		var kwParts []string
		kwParts = append(kwParts, "控制面板", "Control Panel")
		var dedupeKey string
		if meta, ok := controlPanelCLSIDMeta[clsid]; ok {
			if meta.keywords != "" {
				kwParts = append(kwParts, meta.keywords)
			}
			if meta.dedupeTool != "" {
				dedupeKey = canonicalAppPath(filepath.Join(sys32Dir, meta.dedupeTool))
			}
		} else if strings.Contains(strings.ToLower(name), "字体") || strings.EqualFold(name, "Fonts") {
			kwParts = append(kwParts, "Fonts 字体")
			// Localized Control Panel Fonts path (e.g. "::{...}\0\字体") fails
			// SHCreateItemFromParsingName; canonical "shell:Fonts" both launches
			// and extracts the native Fonts icon reliably.
			if clsid == "" {
				launch = "shell:Fonts"
				iconTarget = "shell:Fonts"
			}
		}

		out = append(out, discoveredAppEntry{
			app: InstalledApp{
				Name:        name,
				Kind:        "system",
				Launch:      launch,
				IconTarget:  iconTarget,
				Description: "控制面板 · 系统组件",
				Keywords:    strings.Join(kwParts, " "),
			},
			dedupeKey: dedupeKey,
		})
	}
	return out
}

// discoverWindowsSystemTools returns curated built-in Windows system utilities,
// MMC snap-ins, CPL applets, and shell folders verified to exist on this machine.
// Entries that already exist in Start Menu / AppsFolder / Control Panel merge
// cleanly by canonical path or name to enrich keywords and Kind without duplicates.
func discoverWindowsSystemTools() []discoveredAppEntry {
	winDir, sys32Dir, _ := windowsDirs()
	fileExists := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && !st.IsDir()
	}

	type toolSpec struct {
		name        string
		relPath     string // relative to System32 unless starts with `..\` or `shell:`
		args        string
		iconRelPath string
		description string
		keywords    string
		dedupeKey   string
	}

	specs := []toolSpec{
		{
			name:        "控制面板",
			relPath:     "control.exe",
			description: "Windows 控制面板",
			keywords:    "Control Panel control.exe cpl 控制面板 系统设置",
		},
		{
			name:        "网络连接",
			relPath:     "ncpa.cpl",
			description: "控制面板 · 更改适配器选项 (ncpa.cpl)",
			keywords:    "Network Connections ncpa.cpl adapter ethernet wifi vpn 网卡 适配器 网络连接 以太网",
		},
		{
			name:        "磁盘管理",
			relPath:     "diskmgmt.msc",
			description: "Windows 系统工具 · diskmgmt.msc",
			keywords:    "Disk Management diskmgmt.msc partition volume drive 磁盘管理 分区 硬盘 卷",
		},
		{
			name:        "设备管理器",
			relPath:     "devmgmt.msc",
			description: "Windows 系统工具 · devmgmt.msc",
			keywords:    "Device Manager devmgmt.msc hardware driver 设备管理器 硬件 驱动",
		},
		{
			name:        "计算机管理",
			relPath:     "compmgmt.msc",
			description: "Windows 系统工具 · compmgmt.msc",
			keywords:    "Computer Management compmgmt.msc 计算机管理 磁盘 服务 事件",
		},
		{
			name:        "服务",
			relPath:     "services.msc",
			description: "Windows 系统工具 · services.msc",
			keywords:    "Services services.msc daemon 系统服务 服务管理",
		},
		{
			name:        "任务管理器",
			relPath:     "Taskmgr.exe",
			description: "Windows 系统工具 · Taskmgr.exe",
			keywords:    "Task Manager taskmgr process cpu memory gpu 进程 性能 启动项 任务管理器",
		},
		{
			name:        "注册表编辑器",
			relPath:     `..\regedit.exe`,
			description: "Windows 系统工具 · regedit.exe",
			keywords:    "Registry Editor regedit reg 注册表 注册表编辑器",
		},
		{
			name:        "本地组策略编辑器",
			relPath:     "gpedit.msc",
			description: "Windows 系统工具 · gpedit.msc",
			keywords:    "Group Policy Editor gpedit.msc 组策略 本地组策略编辑器",
		},
		{
			name:        "本地安全策略",
			relPath:     "secpol.msc",
			description: "Windows 系统工具 · secpol.msc",
			keywords:    "Local Security Policy secpol.msc 安全策略 本地安全策略",
		},
		{
			name:        "事件查看器",
			relPath:     "eventvwr.msc",
			description: "Windows 系统工具 · eventvwr.msc",
			keywords:    "Event Viewer eventvwr.msc logs 系统日志 事件查看器",
		},
		{
			name:        "任务计划程序",
			relPath:     "taskschd.msc",
			description: "Windows 系统工具 · taskschd.msc",
			keywords:    "Task Scheduler taskschd.msc cron 计划任务 定时任务 任务计划程序",
		},
		{
			name:        "性能监视器",
			relPath:     "perfmon.msc",
			description: "Windows 系统工具 · perfmon.msc",
			keywords:    "Performance Monitor perfmon.msc 性能监视器",
		},
		{
			name:        "资源监视器",
			relPath:     "resmon.exe",
			description: "Windows 系统工具 · resmon.exe",
			keywords:    "Resource Monitor resmon network port cpu disk 资源监视器 端口 句柄",
		},
		{
			name:        "系统配置",
			relPath:     "msconfig.exe",
			description: "Windows 系统工具 · msconfig.exe",
			keywords:    "System Configuration msconfig boot 引导 启动 系统配置",
		},
		{
			name:        "系统信息",
			relPath:     "msinfo32.exe",
			description: "Windows 系统工具 · msinfo32.exe",
			keywords:    "System Information msinfo32 bios hardware 系统信息 硬件摘要",
		},
		{
			name:        "系统属性",
			relPath:     "sysdm.cpl",
			description: "Windows 系统组件 · sysdm.cpl",
			keywords:    "System Properties sysdm.cpl computer name remote performance 高级系统设置 计算机名 系统属性",
		},
		{
			name:        "系统环境变量设置",
			relPath:     "rundll32.exe",
			args:        "sysdm.cpl,EditEnvironmentVariables",
			iconRelPath: "sysdm.cpl",
			description: "Windows 系统属性 · 编辑环境变量",
			keywords:    "Environment Variables sysdm.cpl path env 环境变量 高级系统设置",
			dedupeKey:   "sys:edit-environment-variables",
		},
		{
			name:        "程序和功能",
			relPath:     "appwiz.cpl",
			description: "控制面板 · 卸载或更改程序 (appwiz.cpl)",
			keywords:    "Programs and Features appwiz.cpl uninstall 卸载程序 添加删除程序 程序和功能",
		},
		{
			name:        "高级安全 Windows Defender 防火墙",
			relPath:     "WF.msc",
			description: "Windows 系统工具 · WF.msc",
			keywords:    "Windows Defender Firewall Advanced Security wf.msc 防火墙 高级防火墙 入站规则 出站规则",
		},
		{
			name:        "证书管理器（当前用户）",
			relPath:     "certmgr.msc",
			description: "Windows 系统工具 · certmgr.msc",
			keywords:    "Certificates Current User certmgr.msc ssl ca 证书 证书管理器",
		},
		{
			name:        "证书管理器（本地计算机）",
			relPath:     "certlm.msc",
			description: "Windows 系统工具 · certlm.msc",
			keywords:    "Certificates Local Machine certlm.msc ssl ca 本地计算机证书 证书管理器",
		},
		{
			name:        "共享文件夹",
			relPath:     "fsmgmt.msc",
			description: "Windows 系统工具 · fsmgmt.msc",
			keywords:    "Shared Folders fsmgmt.msc smb 共享 共享文件夹",
		},
		{
			name:        "本地用户和组",
			relPath:     "lusrmgr.msc",
			description: "Windows 系统工具 · lusrmgr.msc",
			keywords:    "Local Users and Groups lusrmgr.msc 用户 组 账户管理",
		},
		{
			name:        "高级用户帐户",
			relPath:     "netplwiz.exe",
			description: "Windows 系统组件 · netplwiz.exe",
			keywords:    "User Accounts netplwiz userpasswords2 自动登录 用户账户",
		},
		{
			name:        "磁盘清理",
			relPath:     "cleanmgr.exe",
			description: "Windows 系统工具 · cleanmgr.exe",
			keywords:    "Disk Cleanup cleanmgr 垃圾清理 磁盘清理",
		},
		{
			name:        "远程桌面连接",
			relPath:     "mstsc.exe",
			description: "Windows 系统工具 · mstsc.exe",
			keywords:    "Remote Desktop Connection mstsc rdp 远程桌面",
		},
		{
			name:        "命令提示符",
			relPath:     "cmd.exe",
			description: "Windows 系统工具 · cmd.exe",
			keywords:    "Command Prompt cmd terminal console 命令行 终端 命令提示符",
		},
		{
			name:        "Windows PowerShell",
			relPath:     `WindowsPowerShell\v1.0\powershell.exe`,
			description: "Windows 系统工具 · powershell.exe",
			keywords:    "PowerShell ps terminal shell 终端",
		},
		{
			name:        "文件资源管理器",
			relPath:     `..\explorer.exe`,
			description: "Windows 系统组件 · explorer.exe",
			keywords:    "File Explorer explorer.exe 我的电脑 此电脑 文件管理器 资源管理器",
		},
		{
			name:        "DirectX 诊断工具",
			relPath:     "dxdiag.exe",
			description: "Windows 系统工具 · dxdiag.exe",
			keywords:    "DirectX Diagnostic Tool dxdiag gpu 显卡 诊断",
		},
		{
			name:        "关于 Windows",
			relPath:     "winver.exe",
			description: "Windows 系统组件 · winver.exe",
			keywords:    "About Windows winver version 系统版本 版本号",
		},
		{
			name:        "字符映射表",
			relPath:     "charmap.exe",
			description: "Windows 系统工具 · charmap.exe",
			keywords:    "Character Map charmap unicode 特殊符号 字符映射表",
		},
		{
			name:        "屏幕键盘",
			relPath:     "osk.exe",
			description: "Windows 辅助功能 · osk.exe",
			keywords:    "On-Screen Keyboard osk 虚拟键盘 屏幕键盘",
		},
		{
			name:        "放大镜",
			relPath:     "Magnify.exe",
			description: "Windows 辅助功能 · Magnify.exe",
			keywords:    "Magnifier magnify 缩放 放大镜",
		},
		{
			name:        "回收站",
			relPath:     "shell:RecycleBinFolder",
			description: "Windows 系统组件 · 回收站",
			keywords:    "Recycle Bin trash 垃圾桶 回收站",
			dedupeKey:   "shell:recyclebinfolder",
		},
	}

	out := make([]discoveredAppEntry, 0, len(specs))
	for _, sp := range specs {
		if strings.HasPrefix(strings.ToLower(sp.relPath), "shell:") {
			out = append(out, discoveredAppEntry{
				app: InstalledApp{
					Name:        sp.name,
					Kind:        "system",
					Launch:      sp.relPath,
					IconTarget:  sp.relPath,
					Description: sp.description,
					Keywords:    sp.keywords,
				},
				dedupeKey: sp.dedupeKey,
			})
			continue
		}

		fullPath := filepath.Clean(filepath.Join(sys32Dir, sp.relPath))
		if strings.HasPrefix(sp.relPath, `..\`) {
			fullPath = filepath.Clean(filepath.Join(winDir, strings.TrimPrefix(sp.relPath, `..\`)))
		}
		if !fileExists(fullPath) {
			continue
		}
		iconTarget := fullPath
		if sp.iconRelPath != "" {
			cand := filepath.Clean(filepath.Join(sys32Dir, sp.iconRelPath))
			if fileExists(cand) {
				iconTarget = cand
			}
		}
		dedupeKey := sp.dedupeKey
		if dedupeKey == "" {
			dedupeKey = canonicalAppPath(fullPath)
			if sp.args != "" {
				dedupeKey += "|" + strings.ToLower(strings.TrimSpace(sp.args))
			}
		}
		out = append(out, discoveredAppEntry{
			app: InstalledApp{
				Name:        sp.name,
				Kind:        "system",
				Launch:      fullPath,
				Args:        sp.args,
				TargetPath:  fullPath,
				IconTarget:  iconTarget,
				Description: sp.description,
				Keywords:    sp.keywords,
			},
			dedupeKey: dedupeKey,
		})
	}
	return out
}

// discoverWindowsSettingsPages returns commonly used Windows 10/11 Settings
// (ms-settings:) pages so users can jump straight to Display, Bluetooth, Proxy,
// Windows Update, Apps, Storage, etc. All entries share the native Windows
// Settings app icon for fast cached extraction.
func discoverWindowsSettingsPages() []discoveredAppEntry {
	type settingSpec struct {
		name     string
		uri      string
		keywords string
	}
	specs := []settingSpec{
		{"Windows 设置", "ms-settings:", "Settings Windows 设置 系统设置"},
		{"Windows 更新", "ms-settings:windowsupdate", "Windows Update 系统更新 检查更新 补丁"},
		{"显示设置", "ms-settings:display", "Display monitor resolution scale refresh brightness 分辨率 缩放 多显示器 亮度 刷新率 夜间模式"},
		{"声音设置", "ms-settings:sound", "Sound audio volume speaker mic output input 声音 音量 扬声器 麦克风 音频设备"},
		{"蓝牙和设备", "ms-settings:bluetooth", "Bluetooth devices peripheral 蓝牙 耳机 外设"},
		{"打印机和扫描仪", "ms-settings:printers", "Printers Scanners 打印机 扫描仪"},
		{"网络和 Internet", "ms-settings:network", "Network Internet connection 网络 状态"},
		{"Wi-Fi 设置", "ms-settings:network-wifi", "Wi-Fi WLAN wireless 无线网络"},
		{"以太网设置", "ms-settings:network-ethernet", "Ethernet LAN wired 有线网络 以太网"},
		{"代理设置", "ms-settings:network-proxy", "Proxy HTTP SOCKS PAC 代理 服务器 代理设置"},
		{"VPN 设置", "ms-settings:network-vpn", "VPN virtual private network 虚拟专用网"},
		{"已安装的应用", "ms-settings:appsfeatures", "Installed Apps Features uninstall 已安装的应用 卸载 应用和功能"},
		{"默认应用", "ms-settings:defaultapps", "Default Apps browser file association 默认应用 默认程序 默认浏览器"},
		{"启动应用", "ms-settings:startupapps", "Startup Apps boot autorun 开机启动 启动项"},
		{"存储设置", "ms-settings:storagesense", "Storage Sense disk cleanup space 存储空间 磁盘空间 临时文件"},
		{"电源和电池", "ms-settings:powersleep", "Power Battery Sleep Screen 睡眠 熄屏 电池 电源模式"},
		{"个性化", "ms-settings:personalization", "Personalization wallpaper background theme 个性化 壁纸 主题"},
		{"颜色与深色模式", "ms-settings:colors", "Colors Dark Mode Light Theme accent 深色模式 浅色模式 颜色 透明效果"},
		{"任务栏设置", "ms-settings:taskbar", "Taskbar tray system icons 任务栏 托盘"},
		{"日期和时间设置", "ms-settings:dateandtime", "Date Time Timezone Clock 日期 时间 时区"},
		{"语言和区域", "ms-settings:regionlanguage", "Language Region IME Keyboard 语言 输入法 区域"},
		{"账户信息", "ms-settings:yourinfo", "Account User Profile Microsoft 账户 账号 登录"},
		{"Windows 安全中心", "ms-settings:windowsdefender", "Windows Security Defender antivirus virus 安全中心 病毒 防护 杀毒"},
		{"剪贴板设置", "ms-settings:clipboard", "Clipboard History 剪贴板 历史记录"},
		{"开发者选项", "ms-settings:developers", "Developer Mode sudo 开发者选项 开发者模式"},
		{"远程桌面设置", "ms-settings:remotedesktop", "Remote Desktop RDP 远程桌面开关"},
		{"系统关于", "ms-settings:about", "About PC specs device name 关于 系统信息 电脑配置"},
		{"可选功能", "ms-settings:optionalfeatures", "Optional Features WSL Hyper-V OpenSSH 可选功能"},
	}

	out := make([]discoveredAppEntry, 0, len(specs))
	for _, sp := range specs {
		desc := "Windows 设置"
		if sp.uri == "ms-settings:" {
			desc = "Windows 设置 · Settings"
		}
		out = append(out, discoveredAppEntry{
			app: InstalledApp{
				Name:        sp.name,
				Kind:        "system",
				Launch:      sp.uri,
				IconTarget:  windowsSettingsAppIconTarget,
				Description: desc,
				Keywords:    sp.keywords + " " + sp.uri,
			},
			dedupeKey: strings.ToLower(sp.uri),
		})
	}
	return out
}

// isSystemStartMenuShortcut identifies Windows built-in shortcuts located under
// System Tools / Administrative Tools / Accessories / Accessibility or targeting
// core Windows utilities so they receive the "system" kind consistently.
func isSystemStartMenuShortcut(shortcutPath, targetPath string) bool {
	lowPath := strings.ToLower(shortcutPath)
	for _, folder := range []string{
		`\system tools\`,
		`\administrative tools\`,
		`\accessibility\`,
		`\accessories\`,
		`\windows powershell\`,
	} {
		if strings.Contains(lowPath, folder) {
			return true
		}
	}
	lowBase := strings.ToLower(filepath.Base(shortcutPath))
	switch lowBase {
	case "administrative tools.lnk", "file explorer.lnk", "control panel.lnk":
		return true
	}
	if targetPath != "" {
		winDir, _, _ := windowsDirs()
		lowTarget := strings.ToLower(filepath.Clean(targetPath))
		lowWin := strings.ToLower(winDir) + `\`
		if strings.HasPrefix(lowTarget, lowWin) {
			ext := strings.ToLower(filepath.Ext(lowTarget))
			if ext == ".msc" || ext == ".cpl" {
				return true
			}
		}
	}
	return false
}
