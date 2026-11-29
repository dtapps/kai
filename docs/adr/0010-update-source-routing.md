# ADR-0010：更新源按页面配置路由

> status: 已采纳（生效中） · last_verified: 2026-11-29 · 决策日期：2026-08-15

## 背景

Kai 同时发布到 GitHub 与 CNB，两者都可能因网络环境而不可用。更新源是用户可决策项，不应与界面语言绑定，也不能只切换下载地址而仍用另一源检测版本。

## 决策

- `updater.source` 支持 `github` / `cnb`，默认 `github`，在「设置 → 通用 → 更新源」配置。
- CNB 选项始终可见；构建未注入 `CNB_TOKEN` 时禁用。Token 是否可用通过运行时字段暴露给前端，不持久化，也不返回 Token 本身。
- 缺失、非法或缺少 Token 的 CNB 配置规范化为 GitHub。
- `mirrorProvider` 每次 `Check` / `Download` 时实时读取 `updater.source`，检测、下载与校验均只使用所选源，不跨源回退。
- 更新源与预发布通道保存后，在下一次检测时生效，无需重启。
- 稳定版比较版本号；预发布使用 `SHA256SUMS` 注释中的 `build_time` / `git_commit` 与本机构建信息比较。
- 资源匹配只认 `updater-` 前缀的升级包，避免把安装包当自更新文件。

## 后果

正面：

- 用户可明确控制更新流量，切换界面语言不会改变更新源。
- 设置页可直接发现 CNB 不可用的原因，无需手动编辑配置文件。
- 复用官方 `updater.Provider` 接口与资源匹配类型，升级 Wails 时改动可控。

约束：

- CNB 源需要只读 Token；匿名请求可能返回 401。
- 预发布比较依赖可靠的构建时间/commit 元数据，缺失时跳过更新。
- 资源命名必须包含平台与架构字符串，否则 matcher 找不到。
- GitHub 与 CNB 的 API 字段不同，新增逻辑需要同时覆盖两个源的测试。

## 证据

- `main.go`：注入更新源与预发布通道的实时读取函数，初始化 `app.Updater`。
- `mirror_updater.go`：`selectedSource`、`Check`、`Download`、`fetchChecksumViaMirror`。
- `internal/settings/service.go`：`UpdaterConfig.Source`、`NormalizedSource`、默认值。
- `internal/service/config_wrapper.go`：`GetConfig` / `SaveConfig` 暴露并保存更新源。
- `frontend/src/components/settings/GeneralTab.svelte`：更新源选择与 CNB 禁用态。
- `mirror_updater_test.go`：双源隔离、稳定版与预发布回归测试。
