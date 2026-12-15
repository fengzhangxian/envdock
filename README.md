# EnvDock 环境坞

[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](./LICENSE)
[![Platform](https://img.shields.io/badge/Platform-Windows%2010%2F11%20%7C%20macOS%2013%2B-blue.svg)](https://github.com/fengzhangxian/envdock/releases)
[![Release](https://img.shields.io/github/v/release/fengzhangxian/envdock)](https://github.com/fengzhangxian/envdock/releases/latest)

EnvDock 是一款开源的跨平台本地开发与 AI 协作工作台（支持 **Windows 10/11** 与 **macOS 13+** Apple Silicon / Intel），基于 Go + 原生 WebView（MyGo：Windows WebView2 / macOS WKWebView）构建。集中管理本机中间件、连接配置、环境变量、网页收藏与全局快速搜索，并通过本地 MCP 协议向受信任的 AI 客户端开放已授权能力。

## 安装与更新

### Windows

需要 Windows 10/11 和 Microsoft Edge WebView2 Runtime。推荐直接从 [GitHub Releases](https://github.com/fengzhangxian/envdock/releases/latest) 下载带版本号的 `.exe` 安装包（如 `EnvDock-v0.5.0-windows-amd64-setup.exe` 或 `EnvDock-v0.5.0-windows-arm64-setup.exe`）双击安装或直接覆盖升级（安装程序会自动停止运行中的旧版工作台、处理后台占锁并保留本地数据）；也可以下载 `.zip` 压缩包，解压后使用 PowerShell 7 运行：

```powershell
pwsh -NoProfile -ExecutionPolicy Bypass -File .\install.ps1
```

安装完成后，从开始菜单或桌面快捷方式打开 EnvDock。EnvDock 以管理员权限运行：普通方式启动时会由 Windows 弹出 UAC 确认，取消则不会启动。默认安装目录为 `%LOCALAPPDATA%\Programs\EnvDock`，数据目录为 `%LOCALAPPDATA%\EnvDock\Data`。「登录时启动」使用当前用户计划任务，不会在登录时弹出 UAC。

### macOS（Apple Silicon / Intel）

需要 macOS 13 (Ventura) 及以上版本，无需安装 WebView 运行时或第三方文件索引软件：

- **Apple Silicon（M1 / M2 / M3 / M4）**：下载 `EnvDock-v<版本>-darwin-arm64.zip`
- **Intel Mac**：下载 `EnvDock-v<版本>-darwin-amd64.zip`

解压后将 `EnvDock.app` 拖入「应用程序（`/Applications`）」即可打开。首次启动如遇到 macOS 未公证提示，可在访达中右键点击 `EnvDock.app` 选择「打开」，或在终端执行：

```bash
xattr -dr com.apple.quarantine /Applications/EnvDock.app
```

数据目录位于 `~/Library/Application Support/EnvDock/Data`；登录自启使用 `~/Library/LaunchAgents/com.envdock.app.plist`。

应用内置「关于 → 软件更新」，在 Windows 和 macOS 上均支持自动检测 GitHub 新版本、校验 SHA-256 并一键下载升级重启。

## 主要功能

- **中间件**：扫描本机安装项，确认后登记。Windows 支持 Windows 服务与本地 `.exe`/`.bat`/`.cmd`（Job Object 管理进程树）；macOS 支持 **Homebrew 服务（`brew services`）** 与独立本地可执行进程（POSIX 进程组管理）并通过 `lsof` 探测监听端口。可勾选批量启停，或按场景管理一组实例。
- **环境配置**：连接地址与认证信息分开录入。每条配置可添加自定义字段，敏感字段在 Windows 使用 **DPAPI** 加密保存，在 macOS 使用 **登录钥匙串（Keychain）+ AES-256-GCM** 加密保存；列表不展开凭据，可按条目禁用 AI 访问。
- **环境变量**：Windows 管理用户/系统注册表环境变量（`;` 分隔）；macOS 在 `~/.zshrc` 中维护受管块并同步 `launchctl` 会话环境（`:` 分隔），同时提供 `/etc/paths` 系统路径只读查看。编辑 `PATH` 等路径变量时自动提供逐行增删、调序与去重。
- **快速搜索悬浮条**：全局快捷键跨显示器随光标呼出（Windows 默认 `Alt+Space` / 支持双击 `Ctrl`，macOS 默认 `Option+Space`）。一次检索本机应用（`a`，Windows 开始菜单/商店应用，macOS `/Applications` `.app` 与原生图标）、本机文件（`l`，Windows 使用 **Everything**，macOS 原生集成内置 **Spotlight `mdfind`** 免安装）、环境配置（`c`）、中间件/场景（`m`）、环境变量（`e`）与网页收藏（`f`/`w`），全平台支持双向模糊拼音、英文模糊匹配、点击频次学习排序与右侧 Markdown / Mermaid / 图片实时预览。
- **网页收藏**：卡片式网格浏览，自动提取网站 Favicon 图标与氛围光。支持自动发现 Chrome / Edge / Ego Lite / Brave / Arc / Vivaldi / Opera 等 Chromium 浏览器书签与 Infinity 新标签页数据，支持基于系统原生文件系统事件（Windows 目录监听 / macOS `kqueue`）的秒级实时单向同步。
- **MCP 审计、主题、备份与自动更新**：Windows 通过当前用户命名管道、macOS 通过当前用户 `0600` Unix Domain Socket 提供本地 MCP 接入，自动记录调用进程链与中文动作摘要；内置 17 套主题、独立密码加密备份与 GitHub 自动更新。

## 接入 AI 客户端

在「MCP 接入」复制 stdio 配置，粘贴到受信任客户端的 MCP 设置。保持 EnvDock 运行或隐藏在托盘即可通过当前用户专用的本地通道通信（Windows 命名管道 / macOS Unix Domain Socket）。助手可读取未禁用条目的原始凭据，只向受信任的客户端配置此连接。

MCP 可控制桌面端已登记的中间件、管理 AI 可访问的配置、查询环境变量并修改用户级变量。系统级环境变量默认脱敏，只有指定完整名称并开启 `includeValues` 才返回对应原值。程序登记、系统级变量写入、备份、审计和软件更新由桌面端执行。

## 从源码构建

安装 Go 1.24 或更高版本：

```powershell
# Windows 本地构建与打包
go test ./...
go vet ./...
pwsh -NoProfile -File .\scripts\build-windows.ps1 -OutputDirectory .\dist -Version 0.5.0 -Installer

# 从 Windows 交叉构建 macOS .app 压缩包（零 CGO）
pwsh -NoProfile -File .\scripts\build-macos-from-windows.ps1 -OutputDirectory .\dist -Architecture arm64 -Version 0.5.0
pwsh -NoProfile -File .\scripts\build-macos-from-windows.ps1 -OutputDirectory .\dist -Architecture amd64 -Version 0.5.0
```

在 macOS 上原生构建 `.app`、`.zip` 和 `.dmg`：

```bash
go test ./...
go vet ./...
./scripts/build-macos.sh --arch arm64 --version 0.5.0 --output ./dist --dmg
```

验证 Windows 服务包装器的启停和子进程端口归属（需管理员 PowerShell 7，仅创建并清理一次性测试服务）：

```powershell
.\integration\accept-windows-service.ps1 -Run
```

## 自动发布流水线

仓库通过两条完全独立的 GitHub Actions 流水线实现 **Windows / macOS 异步并行发布**：

- **Windows 发布**（`.github/workflows/release-windows.yml`）：在 `windows-latest` 构建 `amd64` / `arm64` 的 `.zip` 与 `-setup.exe` 安装包，独立上传至对应 Release 并写入 Windows 区块的 SHA-256 校验值。
- **macOS 发布**（`.github/workflows/release-macos.yml`）：在 `macos-latest` 原生构建 `arm64` / `amd64` 的 `.zip` 与 `.dmg`，独立上传至同一 Release 并安全合并 macOS 区块的 SHA-256 校验值。

触发方式：
1. **双平台同时异步发布**：推送 `v*` 版本标签（如 `git tag -a v0.5.6 -m "EnvDock v0.5.6" && git push origin v0.5.6`），两条流水线各自独立运行、互不阻塞；如需自定义中文发行说明，可在推标签前后先创建同名 Release，流水线会自动保留原说明并合并各平台资产与 SHA-256。
2. **单平台独立补发/重跑**：在 GitHub Actions 中手动触发 `Release Windows` 或 `Release macOS`（`workflow_dispatch`），传入目标 `tag` 即可单独构建并更新该平台产物。

## 开源协议

本项目基于 [MIT License](./LICENSE) 开源。欢迎提交 Issue 与 Pull Request。
