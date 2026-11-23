# EnvDock 环境坞

　　EnvDock 是面向本地 AI 开发的 Windows 工作台。通过 MyGo 桌面界面管理原生中间件、连接配置、环境变量和网页入口；外部 AI 客户端通过本地 MCP 查询和执行已授权的操作。

## 安装

　　需要 Windows 10/11 和 Microsoft Edge WebView2 Runtime。推荐直接下载 Release 中的 `.exe` 安装包（如 `EnvDock-windows-amd64-setup.exe` 或 `EnvDock-windows-arm64-setup.exe`）双击完成安装；也可以下载 `.zip` 压缩包，解压后使用 PowerShell 7 运行：

```powershell
pwsh -NoProfile -ExecutionPolicy Bypass -File .\install.ps1
```

　　安装完成后，从开始菜单或桌面快捷方式打开 EnvDock。EnvDock 只以管理员权限运行：普通方式启动时会由 Windows 弹出 UAC 确认，取消则不会启动。默认安装目录为当前用户的 `%LOCALAPPDATA%\Programs\EnvDock`，数据目录为 `%LOCALAPPDATA%\EnvDock\Data`。更新前先从托盘退出 EnvDock。通过 Windows「设置 → 应用」或安装目录卸载程序卸载时，默认保留用户数据并清理登录启动任务。

　　「登录时启动」使用当前用户的计划任务，以最高权限在登录时启动，不会在登录时弹出 UAC；关闭该选项会同时删除任务。

## 日常使用

- **中间件**：扫描本机安装项，确认后登记。支持 Windows 服务和本机 `.exe`、`.bat`、`.cmd`，可以多版本、多实例并存；只登记可信的程序和脚本。可勾选批量启停，或按场景管理一组实例。启动探活使用本机 TCP 连接；Windows 服务启停需要当前用户已有对应权限。独占进程服务的端口可归属到服务进程或能验证进程身份的后代；无法打开服务进程时只归属该进程自身端口，不推断后代；共享进程服务不会推断端口归属。启动后若无法确认 TCP 就绪，工作台同时报告已启动状态和探活结果。原生进程通过 Windows Job Object 管理，停止或退出工作台时结束受管进程树；退出工作台不停止 Windows 服务。
- **环境配置**：连接地址与认证信息分开录入。每条配置可添加自定义字段（如端口、库名、AppKey），勾选「敏感」的字段值与密码一样由 Windows DPAPI 加密保存；列表不展开凭据，按条目禁用 AI 访问。复制到 skill 的引用只包含查询说明及条目标识。
- **环境变量**：默认管理当前用户变量，也可查看和修改系统级变量。已运行进程不会重读其继承的环境，必要时重新打开终端或应用。
- **网页收藏**：分组、标签和描述用于整理检索，按需预览，不与桌面配置库共用登录信息。正式访问使用系统默认浏览器。
- **MCP 记录与备份**：请求记录使用脱敏摘要，可设保留天数与条数上限、清空或导出。备份以单独的密码加密，可在另一台 Windows 设备导入；同一记录 ID 冲突时停止导入，不覆盖已有数据。备份不包含审计和 Windows 注册表设置（含环境变量、登录时启动）。导出备份或审计请使用新文件名，避免覆盖旧文件。

## 接入 AI 客户端

　　在「MCP 接入」复制 stdio 配置，粘贴到受信任客户端的 MCP 设置。令 EnvDock 保持运行或隐藏在托盘；从托盘退出后，MCP 连接随之关闭。MCP 客户端进程不需要管理员权限，它通过当前用户专用的本地命名管道与已提权的工作台通信。助手可读取未禁用条目的原始凭据，只向受信任的客户端配置此连接，并避免在由第三方托管的模型上下文中使用未经许可的公司凭据。

　　MCP 可控制桌面端已登记的中间件、管理 AI 可访问的配置、查询环境变量并修改用户级变量。环境变量独立于配置库的条目开关：用户级查询会返回原值；系统级默认脱敏，只有指定完整名称并开启 `includeValues` 才返回对应原值。程序登记、系统级变量写入、备份和审计管理由桌面端执行。

## 从源码构建

　　在 Windows 上安装 Go 1.27.3 或更高的兼容版本，然后运行：

```powershell
go test ./...
go vet ./...
pwsh -NoProfile -File .\scripts\build-windows.ps1 -OutputDirectory .\dist -Version 0.1.0 -Installer
```

　　要验证 Windows 服务包装器的启停和子进程端口归属，在管理员 PowerShell 7 中执行以下命令。测试只创建并删除一次性、手动启动的本地服务，不操作已有服务。

```powershell
.\integration\accept-windows-service.ps1 -Run
```
