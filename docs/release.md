# 发布手册

> status: 有效 · last_verified: 2026-11-29 · 基线 `0d9fede`（master）

只讲发版。CI 总览见 `ci/README.md`；secret 的权限与轮换见 `security-privacy.md`；更新器匹配规则见 `configuration.md` §4.4。

## 1. 版本规则

- 版本形如 `vMAJOR.MINOR.PATCH`，当前是 `v0.2.x`（最新 tag `v0.2.7`）。
- 版本号在 Release 工作流里输入：手动触发（`workflow_dispatch`）人工填写；GitHub 定时触发（每天 UTC 00:00，即北京时间 08:00）自动生成 nightly 版本（见下）。CNB Release 没有定时任务，只由 GitHub API 或页面按钮触发，用于镜像 GitHub 已发布产物；CNB Docker 镜像有独立定时任务，不依赖 GitHub 通知。
- 输入 `0.2.8` 与 `v0.2.8` 等价，统一归一成 tag `v0.2.8`。GitHub 由 `dtapps/release-version-action@main`、CNB 由 `docker.cnb.cool/dtapp/plugins/release-version:latest` 在版本门禁中归一化与校验。
- 只允许字母、数字和 `. _ + -`；引号、分号、`@`、`/` 会被拒绝，避免拼出非法 tag 或破坏 Release 配置。
- `buildinfo.Version` 由同一版本号经 `-ldflags` 注入，**不带** `v`；`v` 只属于 tag，不属于二进制版本串。
- 预发布**不接受勾选**，只看版本号后缀，四个渠道：`-rc.N` / `-beta.N` / `-alpha.N` / `-nightly.YYYYMMDD`（如 `v0.2.8-nightly.20260101`）；其余是正式版。
- **每日 Nightly（按日期版本化的预发布）**：schedule 触发等价于手动填 `nightly`；`version-gate` 先把 `nightly` 推导成版本号再走普通发布流程：`<最近正式版 + 1 个补丁>-nightly.<UTC 构建日期>`（最近正式版 `v0.2.7` → tag `v0.2.8-nightly.20261114`）。每天一个 tag，**GitHub / CNB 都只保留最近 3 个 nightly Release**（更早的连 tag 一起删）：GitHub 调用 `scripts/ci/delete-release.sh --platform github --keep 3`；CNB 使用 [`release-cleaner`](https://cnb.cool/dtapp/plugins/release-cleaner) 插件（`by_count` / `keep: 3`），显式保护正式版与 rc / beta / alpha，关闭 `dry_run` 并开启 `delete_git_tag`，清理失败通过 `allowFailure` 保持不阻断发布。
  - 版本基准 = **最近一个正式版 tag + 1 个补丁**（`0.2.7` → `0.2.8`），三个字段共用它：`VERSION_BASE`=`0.2.8`（NSIS/plist）、`VERSION_PKG`=`0.2.8~nightly.20261114`（deb/rpm/arch）、`buildinfo.Version`=`0.2.8-nightly.20261114`。不能沿用正式版号（`0.2.7-nightly.*` 在 semver 里低于 `0.2.7`，客户端会反复提示降级），也不能把裸 `nightly` 当版本号。客户端仍按 SHA256SUMS 里的 `# build_time=` / `# git_commit=` 注释行判断 nightly 是否真的更新。
  - 同一天重跑/补发会先 `gh release delete v<版本> --cleanup-tag` 删同名 Release 再重建（夜间构建 tag 允许覆盖）：避免旧附件堆积，并刷新 `published_at`（客户端 mirror_updater.go 按「预发布 Release 中 published_at 最新」挑选）。
  - 更新内容：与上一个 nightly tag 对比（`release-changelog.sh` 的 nightly 渠道），首次发该渠道时回退到上一个正式版。
  - 仓库 60 天无活动时 GitHub 会自动禁用 scheduled workflow，需去 Actions 页手动恢复。

### 1.1 打包版本派生

不同打包工具对版本串的格式要求不一样。GitHub 由 `dtapps/release-version-action@main`、CNB 由 `docker.cnb.cool/dtapp/plugins/release-version:latest` 的 `version_base` / `version_pkg` 输出派生；工作流 `prepare` job 统一输出：

| 用途                                                              | 值           | 约束                                                                                                               |
|-------------------------------------------------------------------|--------------|--------------------------------------------------------------------------------------------------------------------|
| tag / Release 标题 / 二进制 `buildinfo.Version`                   | `0.2.8-rc.1` | 原样，用户看到的版本                                                                                               |
| Windows NSIS、macOS plist（`build/config.yml` 的 `info.version`） | `0.2.8`      | 必须 `X.Y.Z`。NSIS 模板自己补 `.0` 成 4 段，传 `0.2.8-rc.1` 会报 `invalid VIFileVersion format, should be X.X.X.X` |
| deb / rpm / arch（nfpm）                                          | `0.2.8~rc.1` | 不允许 `-`：rpm 的 `Version` 字段用 `-` 分隔 Version/Release；换成 `~` 后 deb/rpm 都表示「低于正式版」             |

四个渠道统一处理：`0.2.8-nightly.20260101` 同样派生为 `0.2.8`（NSIS / plist）与 `0.2.8~nightly.20260101`（deb/rpm/arch）。 预发布版本在 Windows 文件属性、macOS App 元数据里显示的是去掉后缀的 `0.2.8`，这是 `X.Y.Z` 限制导致的取舍；预发布标识保留在 tag、Release 标题与 App 内版本串里。

版本派生逻辑统一在两版 release-version 插件中，不再由 CNB 脚本派生。

版本号写入 `build/config.yml` 由 `scripts/ci/sync-build-version.sh` 负责：只改**缩进**的 `version` 行（`info.version` / `ios.version`），顶格的 `version: '3'` 是 wails3 配置的 schema 版本不能动；值用什么引号都认（仓库当前用单引号）；写完必须校验，写不进去就直接失败。改了先跑 `sh scripts/ci/sync-build-version.sh --self-test`。

## 2. 发布前检查

1. master 的 PushRequest / Codecov / Coveralls / CNB 流水线全绿。
2. `go.mod`、`frontend/package.json`、两份 CI Dockerfile 的 Wails 版本一致或已确认差异。
3. `build/config.yml` 的 `info.version` 与本次版本一致。
4. 需要签名时，确认对应 secret 已配置（见 §4）。
5. 需要同步镜像时，确认 `SYNC_CNB_TOKEN` 已配置；未配置时同步 job 会跳过，不影响 GitHub Release。
6. 本地至少跑过：

```bash
make check
make check-cross
```

## 3. 工作流：`.github/workflows/release.yml`

手动触发：

```text
Actions → Release → Run workflow
```

输入：

| 输入           | 必填 | 说明                                                                       |
|----------------|------|----------------------------------------------------------------------------|
| `version`      | 是   | 版本号；预发布看后缀，例如 `0.2.8`、`0.2.8-rc.1`、`0.2.8-nightly.20260101` |
| `nsis_version` | 否   | NSIS 版本，留空用 `3.13`                                                   |

`commit` 输入已移除：GitHub 始终构建本次触发所选分支或 tag 对应的提交（`github.sha`）；CNB 同步不再接收 `commit` 参数。

`prerelease` 输入已移除：是否预发布只由版本号后缀决定。布尔输入会和版本号打架 （曾出现 `v0.2.8-rc.1` 没勾 prerelease、正文按正式版渲染的情况）。

job 顺序（`prepare` / `build` / `build-linux` / `release` / `announce` / `sync-cnb` / `notify` 均显式依赖版本门禁或前置 job）：

1. `version-gate`：独立 job，生成统一的 `BUILD_TIME`（`scripts/get-build-time.sh`）与 nightly 日期 → `dtapps/release-version-action@main` 解析版本并校验 Tag → 输出 `tag` / `prerelease` / `version` / `version_base` / `version_pkg`；失败则后续 job 全部不启动。
2. `prepare`：复用门禁输出，补充 `git_commit` / `commit_sha` / `release_title` 等构建参数。
3. `build` + `build-linux`：矩阵构建 6 个组合。
4. `release`：汇总产物 → 生成 `SHA256SUMS` → 校验可发布产物数非零 → 生成发布说明 → 发布 GitHub Release。
5. `announce`：非 nightly 发版公告（Discussions）。
6. `sync-cnb`：触发 CNB 同步。调 CNB API 时只传**版本号**（`env.version`），不传 `commit`。job 输出 `status`（`triggered` / `skipped` / `failed`），供 `notify` 展示。
7. `notify`：ServerChan3 通知（配置了 `SERVERCHAN_SENDKEY` 才发）。正文含 GitHub / CNB 两个平台的 Release 链接、**可点击的提交链接**（短 sha → GitHub commit 页），以及 CNB 镜像同步状态（✅ 已触发 / ⏭ 未配置 / ❌ 触发失败）。CNB 仓库路径是 `dtapp`。

发布说明由 `scripts/ci/render-release-body.sh` 生成，结构固定为 「预发布警示（仅预发布）→ 发布信息 → 下载 → 校验 → 更新内容」； 下载表格里的附件平台 / 架构解析与说明文案由 `scripts/ci/describe-artifact.sh` 提供（被前者 source，表格行由它渲染）； 「更新内容」由 `scripts/ci/release-changelog.sh` 计算：rc 对 rc、beta 对 beta、alpha 对 alpha、nightly 对 nightly、正式版对正式版， 首次发某渠道时回退到上一个正式版，挑不出基准会直接让 job 失败而不是谎报「首次发布」。

CNB 镜像 GitHub 的正文，所以正文格式只改这三个脚本。改了先本地自检：

```bash
sh scripts/ci/describe-artifact.sh --self-test
sh scripts/ci/render-release-body.sh --self-test
sh scripts/ci/release-changelog.sh >/dev/null
```

构建矩阵：

| Runner             | GOOS      | GOARCH  | 打包任务                                 |
|--------------------|-----------|---------|------------------------------------------|
| `macos-26`         | `darwin`  | `arm64` | `darwin:package`                         |
| `macos-26-intel`   | `darwin`  | `amd64` | `darwin:package`                         |
| `windows-2025`     | `windows` | `amd64` | `windows:package`（NSIS）                |
| `windows-11-arm`   | `windows` | `arm64` | `windows:package`（NSIS）                |
| `ubuntu-26.04`     | `linux`   | `amd64` | `linux:package`（AppImage/deb/rpm/arch） |
| `ubuntu-26.04-arm` | `linux`   | `arm64` | `linux:package`（AppImage/deb/rpm/arch） |

Linux 单独成 `build-linux` job，跑在组织镜像 `ghcr.io/dtapps/golang/wails3:latest` 里（amd64 / arm64 各一份原生镜像）： 镜像已带 Go / Node / pnpm / wails3 CLI / GTK4 / WebKitGTK 6.0 / gcc，省掉原生 runner 上 apt 装依赖、setup-go、`go install wails3` 这几步的分钟级开销。macOS / Windows 用不了容器，仍在 `build` job。

容器内没有 `/dev/fuse`，靠 `APPIMAGE_EXTRACT_AND_RUN=1` 让 appimagetool 解包运行； 容器内进程是 root、工作区属主是 runner 用户，所以要先 `git config --add safe.directory`，否则 `go build` 的 VCS 盖章会失败。

SQLite 驱动：Windows 用 `modernc.org/sqlite`（纯 Go，`CGO_ENABLED=0`）；macOS / Linux 用 `sqlite_mattn` + `CGO_ENABLED=1`（`EXTRA_TAGS=sqlite_mattn`）。

### 3.1 Docker 镜像

- GitHub：独立工作流 `.github/workflows/docker.yml`，每日 UTC 00:00 或手动触发，推送至 `ghcr.io/dtapps/kai`。
- CNB：独立工作流 `.cnb/workflows/docker.yml`，每天北京时间 08:00 或页面按钮独立触发，推送至 `docker.cnb.cool/dtapp/kai`。
- 两端都复用发布版本门禁；镜像标签使用不带 `v` 的 `version`，正式版同时更新 `latest`，预发布只推送版本标签。
- 构建文件为 Wails 生成的 `build/docker/Dockerfile.server`，保持原样；通过 `make deps-node` / `make build-frontend` 生成 `frontend/dist`，使用与 Release 相同的 CI 镜像作为 Go 构建阶段。
- GitHub 使用原生 `ubuntu-26.04` / `ubuntu-26.04-arm` Runner 分别构建，再通过 `docker buildx imagetools create` 合并；CNB 使用原生 amd64 / arm64 Runner 分别构建，再通过 `cnbcool/manifest` 合并。版本、构建时间与提交信息写入 OCI labels。

## 4. 产物与签名

### 4.1 产物命名

| 文件                                  | 用途                   | 是否出现在 Release 下载表 |
|---------------------------------------|------------------------|---------------------------|
| `Kai-<v>-darwin-arm64.zip`            | macOS Apple 芯片安装包 | 是                        |
| `Kai-<v>-darwin-amd64.zip`            | macOS Intel 安装包     | 是                        |
| `Kai-<v>-windows-amd64-install.exe`   | Windows x64 安装包     | 是                        |
| `Kai-<v>-windows-arm64-install.exe`   | Windows ARM64 安装包   | 是                        |
| `Kai-<v>-linux-<arch>.AppImage`       | Linux 便携版           | 是                        |
| `Kai-<v>-linux-<arch>.deb`            | Debian/Ubuntu 安装包   | 是                        |
| `Kai-<v>-linux-<arch>.rpm`            | Fedora/RHEL 安装包     | 是                        |
| `Kai-<v>-linux-<arch>.pkg.tar.zst`    | Arch Linux 安装包      | 是                        |
| `updater-Kai-<v>-darwin-<arch>.zip`   | macOS 自更新包         | 否（隐藏）                |
| `updater-Kai-<v>-windows-<arch>.zip`  | Windows 自更新包       | 否（隐藏）                |
| `updater-Kai-<v>-linux-<arch>.tar.gz` | Linux 自更新包         | 否（隐藏）                |
| `SHA256SUMS`                          | 全局校验和             | 资产有，下载表不列        |
| `BUILD_TIME` / `GIT_COMMIT`           | 仅预发布版本附带       | 资产有，下载表不列        |

macOS 产物是 `.app` 的 zip，不是 dmg。自更新包必须是 `.app` 归档，才能保留签名。

产物名里的版本段不参与平台解析：`scripts/ci/describe-artifact.sh` 从文件名末尾取 os / arch，所以版本号怎么变都不会把 `Kai-0.2.8-darwin-arm64.zip` 解析错。新增产物格式时更新那里的 `parse_artifact_name` / `describe_artifact`，否则会落进「压缩包（…），解压即用」的兜底行。

### 4.2 Windows Authenticode

配置以下 secret 后，工作流会先签安装包、再签独立 `Kai.exe`（`windows:sign:installer`、`windows:sign`）：

- `WINDOWS_SIGN_CERTIFICATE`（.pfx 的 base64，或 runner 上的证书路径）
- `WINDOWS_SIGN_CERTIFICATE_PASSWORD`
- `WINDOWS_SIGN_THUMBPRINT`
- `WINDOWS_TIMESTAMP_SERVER`

未配置时跳过签名，用户下载会看到 SmartScreen 提示。

### 4.3 macOS 签名与公证

配置以下 secret 后执行 `darwin:sign:notarize`：

- `APPLE_DEVELOPER_ID_CERTIFICATE`
- `APPLE_DEVELOPER_ID_CERTIFICATE_PASSWORD`
- `APPLE_NOTARIZER_KEYCHAIN_PROFILE`

未配置时产物未签名/未公证，首次打开需要用户在「隐私与安全性」里放行。

## 5. 发布后同步

GitHub Release 发布成功后，`release.yml` 的 `sync-cnb` job 触发 CNB 同步：

| 平台 | job / 触发方式                                                   | 需要的 secret                             | 未配置时 |
|------|------------------------------------------------------------------|-------------------------------------------|----------|
| CNB  | `sync-cnb` 调 `POST /-/build/start`，event `api_trigger_release` | `SYNC_CNB_TOKEN`、可选 `CNB_API_ENDPOINT` | 跳过     |

- CNB 侧 `.cnb/workflows/release.yml` 的 `api_trigger_release` 会下载 GitHub 产物、调用 `scripts/ci/delete-release.sh --platform cnb` 删除同名 Release/Tag、重建 Release 并上传附件；是否预发布同样由版本号后缀推导（`pre_release` 传了也不采信）。
- CNB Release 没有定时任务。它依赖 GitHub 发布完成后通过 API 触发，或通过 `.cnb/web_trigger.yml` 的页面按钮手动执行；CNB Docker 镜像独立定时执行，不经过 `api_trigger_release`。
- 同步 job“尽力而为”：失败只打 `::warning::`，不回滚 GitHub Release。

两端一致性约定：

- **预发布**：只看版本号后缀，不接受人工勾选；各端都不再接收 `PRERELEASE` / `pre_release` 布尔值。
- **标题**：统一 `Kai <tag>`，预发布追加 `(预发布)`。
- **附件名**：与 GitHub 逐字一致（`Kai-0.2.8-darwin-arm64.zip`，版本段不带 `v`）。
- **正文**：CNB 镜像 GitHub 正文，并把链接替换为 CNB 链接。
- **附件清单**：CNB 全量搬运 GitHub 附件，包括 `updater-*`、`BUILD_TIME` / `GIT_COMMIT`、`SHA256SUMS`。
- **构建元数据**：commit 仍作为构建信息写入产物（预发布版的 `GIT_COMMIT` 附件、二进制里的 `buildinfo.GitCommit`）。CNB 下载产物后会与当前检出提交**核对**，对不上就警告，不阻断发布；正式版不带该附件，跳过校验。
- **CNB 发布**：不接收外部 `commit` 参数，Release 重建使用流水线的当前检出提交。

## 6. 更新源与产物对应

- 更新器只匹配 `updater-` 前缀的 `.zip` / `.tar.gz`，并按平台/架构字符串过滤（`pkg/wails-updater-providers/matcher.go`）。
- 稳定版：比较 tag。
- 预发布：读取 `SHA256SUMS` 注释中的 `git_commit` / `build_time`，与本地构建时间/commit 比较；缺少时跳过该预发布更新。
- 下载后校验 `SHA256SUMS`。
- 更新源在「设置 → 通用」配置，默认 GitHub，与界面语言无关；CNB 需要构建期配置只读 `CNB_TOKEN`。检测、下载与校验均使用所选源。

## 7. 回滚与补发

1. GitHub：`sh scripts/ci/delete-release.sh --platform github --tag v<version>`（等价于 `gh release delete v<version> --yes --cleanup-tag`），或页面上删除 Release 与 tag。
2. 用同一版本号重跑 Release 工作流。**工作流不会自动删旧 tag**：`version-gate` job 的校验发现 tag 已存在就失败， 避免把 tag 挪到新提交上、让历史 Release 的对比基准漂移。所以补发前必须先手工执行第 1 步。夜间构建（`*-nightly.*`）例外：同名 tag 允许覆盖，工作流会自己删掉同名 Release + tag 再重建。
3. 镜像平台：CNB 幂等重建（`delete-release.sh --platform cnb --tag` 删旧 Release/Tag 再上传，tag 唯一性由 GitHub 侧保证）。
4. 只想补发某个镜像：单独重跑对应 job 或手动触发其工作流；不要重新构建 GitHub Release，除非产物本身要换。

## 8. 已知缺口（发布前务必核对）

- `build/config.yml` 的初始 `info.version` 是 `0.0.1`；工作流用 `prepare` 输出的 `version_base`（X.Y.Z）覆盖它，脚本是 `scripts/ci/sync-build-version.sh`（见 §1.1），但 App 包内的 `Info.plist` 仍建议发布后抽查。
- `scripts/get-build-time.sh` 生成的是 UTC RFC3339；预发布比较依赖这个格式，不要手改成其它格式。
- 「更新内容」只认 `vX.Y.Z` / `vX.Y.Z-<rc|beta|alpha|nightly>.N` 形式的 tag（nightly 的 N 是日期，如 `.20260101`）；命名不合规的 tag 不会进入对比基准。同渠道对比：nightly 只和上一个 nightly 比，首次发该渠道回退到上一个正式版。
- tag 必须拉全（`version-gate` job 的 `fetch-depth: 0`）：一个 tag 都没有时工作流直接失败，而不是发出一份「首次发布」的错误正文。
- 版本号比已有正式版旧、或 tag 已存在时，`version-gate` job 会在构建前失败，需要先手工清理旧 tag 再重跑。
- Linux 包元数据版本由 `build/linux/Taskfile.yml` 的 `generate:*` 任务注入到 `nfpm.yaml` 的 `${VERSION}`：优先用 `VERSION_PKG`（`~` 代替 `-`），退回 `VERSION`，都没有时是 `0.0.0`（见 §1.1）。
- Linux 打包在 `ghcr.io/dtapps/golang/wails3:latest` 容器里跑，镜像自带 GTK4 + WebKitGTK 6.0 + gcc；appimagetool 靠 `APPIMAGE_EXTRACT_AND_RUN=1` 免 FUSE 运行。镜像若未包含 aarch64 版 appimagetool，`build-linux` 的 arm64 腿会在打包阶段失败。

## 9. 发布后验证清单

- [ ] GitHub Release 有 12 个安装包（macOS 2 / Windows 2 / Linux 8）+ 6 个 `updater-` 包 + `SHA256SUMS`（预发布另有 `BUILD_TIME` / `GIT_COMMIT`）。
- [ ] 正文含「发布信息」表（版本号 / 发布类型 / 提交 / 构建时间）与「校验」节，且 `updater-` 包、`BUILD_TIME`、`GIT_COMMIT` 没有出现在下载表格里。
- [ ] 预发布版本的 Release 标题带「(预发布)」且勾选了 Pre-release；正式版两者都不带。
- [ ] 下载 macOS arm64 包，`unzip` 后 `Kai.app` 能启动；`defaults read .../Info.plist CFBundleShortVersionString` 与版本一致。
- [ ] 下载 Windows 安装包，安装后 `Kai.exe` 能启动，版本号正确。
- [ ] 托盘「检查更新」能识别新版本；预发布版本能被预发布通道识别。
- [ ] CNB Release 页面能打开，附件直链可下载。
- [ ] `updater-` 包只出现在附件里，不出现在下载表格。
- [ ] 通知（如启用）已发出。
