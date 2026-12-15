# EnvDock 项目协作与发布规范

## 发布流程（Windows / macOS 独立异步流水线）

EnvDock 的版本发布已交由 GitHub Actions 的两条独立异步流水线完成，**后续发布不再在本机交叉编译全平台包或手动打包上传全部资产**：

- `.github/workflows/release-windows.yml`：在 `windows-latest` 独立构建并发布 `windows-amd64` / `windows-arm64` 的 `.zip` 与 `-setup.exe`。
- `.github/workflows/release-macos.yml`：在 `macos-latest` 独立原生构建并发布 `darwin-arm64` / `darwin-amd64` 的 `.zip` 与 `.dmg`。
- 两条流水线共用 `scripts/publish-release-assets.py`，通过分平台锚点（`<!-- sha256:windows:start/end -->`、`<!-- sha256:macos:start/end -->`）与回读重试安全合并 Release 正文中的 SHA-256 校验值，并分别上传 `SHA256SUMS-windows.txt`、`SHA256SUMS-macos.txt` 与汇总版 `SHA256SUMS.txt`，兼容应用内自动更新校验（`internal/workbench/update.go`）。

### 标准发版步骤
1. 在 `main` 分支完成验证（`go vet ./...`、`go test ./...`、前端语法检查）并提交推送代码。
2. 创建并推送版本标签（例如 `git tag -a v0.5.6 -m "EnvDock v0.5.6"` 后 `git push origin v0.5.6`），两条平台流水线将自动并行异步构建并上架资产。
3. 如需自定义中文发行说明，可在推标签后（或前）用 `gh release create v0.5.6 --title "EnvDock v0.5.6" --notes-file ...` 预创建 Release 正文，两条流水线会保留原正文并各自合并对应平台的资产与 SHA-256 校验区块。
4. 如只需重跑或补发单一平台，在 GitHub Actions 单独触发 `Release Windows` 或 `Release macOS`（`workflow_dispatch` 传入 `tag`）即可。
