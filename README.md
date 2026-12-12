# EnvDock 环境坞

[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](./LICENSE)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11-blue.svg)](https://github.com/fengzhangxian/envdock/releases)
[![Release](https://img.shields.io/github/v/release/fengzhangxian/envdock)](https://github.com/fengzhangxian/envdock/releases/latest)

EnvDock 是一款开源的 Windows 本地开发与 AI 协作工作台，基于 Go + WebView2（MyGo）构建。集中管理本机中间件、连接配置、环境变量、网页收藏与全局快速搜索，并通过本地 MCP 协议向受信任的 AI 客户端开放已授权能力。

## 安装与更新

需要 Windows 10/11 和 Microsoft Edge WebView2 Runtime。推荐直接从 [GitHub Releases](https://github.com/fengzhangxian/envdock/releases/latest) 下载带版本号的 `.exe` 安装包（如 `EnvDock-v0.4.1-windows-amd64-setup.exe` 或 `EnvDock-v0.4.1-windows-arm64-setup.exe`）双击安装或直接覆盖升级（安装程序会自动停止运行中的旧版工作台、处理后台占锁并保留本地数据）；也可以下载 `.zip` 压缩包，解压后使用 PowerShell 7 运行：

```powershell
pwsh -NoProfile -ExecutionPolicy Bypass -File .\install.ps1
```

应用内置「关于 → 软件更新」，支持自动检测 GitHub 新版本、查看更新日志、校验安装包 SHA-256 并一键下载安装重启。

安装完成后，从开始菜单或桌面快捷方式打开 EnvDock。EnvDock 以管理员权限运行：普通方式启动时会由 Windows 弹出 UAC 确认，取消则不会启动。默认安装目录为当前用户的 `%LOCALAPPDATA%\Programs\EnvDock`，数据目录为 `%LOCALAPPDATA%\EnvDock\Data`。通过 Windows「设置 → 应用」或安装目录卸载程序卸载时，默认保留用户数据并清理登录启动任务。

「登录时启动」使用当前用户的计划任务，以最高权限在登录时启动，不会在登录时弹出 UAC；关闭该选项会同时删除任务。

## 主要功能

- **中间件**：扫描本机安装项，确认后登记。支持 Windows 服务和本机 `.exe`、`.bat`、`.cmd`，可以多版本、多实例并存；只登记可信的程序和脚本。可勾选批量启停，或按场景管理一组实例。启动探活使用本机 TCP 连接；原生进程通过 Windows Job Object 管理，停止或退出工作台时结束受管进程树，退出工作台不停止 Windows 服务。
- **环境配置**：连接地址与认证信息分开录入。每条配置可添加自定义字段（如端口、库名、AppKey），勾选「敏感」的字段值与密码一样由 Windows DPAPI 加密保存；列表不展开凭据，按条目禁用 AI 访问。
- **环境变量**：默认管理当前用户变量，支持一键切换用户/系统范围；编辑 `PATH`、`PSModulePath` 等分号分隔路径变量时自动提供逐行列表模式（支持增删、上下调序、去重与原始文本切换）。
- **快速搜索悬浮条**：支持同时配置两组全局快捷键（默认 `Alt+Space`，支持录制组合键或双击 `Ctrl`），跨显示器随光标呼出。一次检索本机应用（`a`）、Everything 本机文件（`l`，未安装可一键静默安装）、环境配置（`c`）、中间件/场景（`m`）、环境变量（`e`）与网页收藏（`f`/`w`），全部支持双向模糊拼音、英文模糊匹配、目录权重/排除规则与点击频次学习排序；支持多选文件原生拖拽、主题自适应文件图标、右侧 Markdown/Mermaid/图片实时预览，以及文件对话框 `Ctrl+G` 快速跳转与资源管理器直接打字筛选。
- **网页收藏**：卡片式网格浏览，自动提取网站 Favicon 图标与氛围光，按分组、标签和说明整理检索。支持自动发现并导入 Chrome / Edge / Ego Lite / Brave / Vivaldi / Opera 等 Chromium 浏览器书签与 Infinity 新标签页数据，支持基于 Windows 原生文件变更监听的秒级实时增量单向同步（也可选定时轮询）。
- **MCP 审计、主题、备份与自动更新**：自动记录 MCP 调用进程链与中文动作摘要；内置 17 套浅色与深色主题实时预览；支持独立密码加密备份与多策略恢复；支持通过 GitHub Releases 自动检测与一键更新。

## 接入 AI 客户端

在「MCP 接入」复制 stdio 配置，粘贴到受信任客户端的 MCP 设置。保持 EnvDock 运行或隐藏在托盘即可通过当前用户专用的本地命名管道通信，MCP 客户端进程本身不需要管理员权限。助手可读取未禁用条目的原始凭据，只向受信任的客户端配置此连接。

MCP 可控制桌面端已登记的中间件、管理 AI 可访问的配置、查询环境变量并修改用户级变量。系统级环境变量默认脱敏，只有指定完整名称并开启 `includeValues` 才返回对应原值。程序登记、系统级变量写入、备份、审计和软件更新由桌面端执行。

## 从源码构建

在 Windows 上安装 Go 1.27.3 或更高兼容版本，运行：

```powershell
go test ./...
go vet ./...
pwsh -NoProfile -File .\scripts\build-windows.ps1 -OutputDirectory .\dist -Version 0.4.1 -Installer
```

验证 Windows 服务包装器的启停和子进程端口归属（需管理员 PowerShell 7，仅创建并清理一次性测试服务）：

```powershell
.\integration\accept-windows-service.ps1 -Run
```

## 开源协议

本项目基于 [MIT License](./LICENSE) 开源。欢迎提交 Issue 与 Pull Request。
