# 设置默认目标
.DEFAULT_GOAL := setup

# 环境变量优先级高于 .env：include 的赋值会覆盖环境值，先暂存一份
ifeq ($(origin GIT_REMOTE),environment)
    GIT_REMOTE_ENV := $(GIT_REMOTE)
endif

# 加载 .env 文件（如果存在）
ifneq (,$(wildcard ./.env))
    include .env
    export
endif

ifneq ($(GIT_REMOTE_ENV),)
    GIT_REMOTE := $(GIT_REMOTE_ENV)
endif

# 同步/推送目标远程，逗号分隔：GIT_REMOTE=origin,github,gitlab
# 可通过 .env / 环境变量 / 命令行覆盖，未配置时默认 origin。
GIT_REMOTE ?= origin
export GIT_REMOTE

# 前端项目目录
FRONTEND_DIR = frontend

# 前端依赖源（默认官方源；国内镜像可能缺包导致 404，可用 NPM_REGISTRY=... 覆盖）
NPM_REGISTRY ?= https://registry.npmjs.org

# ==================== 构建配置 ====================

# 开发服务器端口
PORT ?= 9247

# Build the source
REPO_SOURCE ?=
# GitHub API Token
GITHUB_TOKEN ?=
# CNB API Token
CNB_TOKEN   ?=
# GitLab API Token
GITLAB_TOKEN ?=
# Gitee API Token
GITEE_TOKEN ?=
# PostHog Project ID
POSTHOG_PROJECT_ID   ?=
# PostHog Project token
POSTHOG_TOKEN   ?=
# 构建时间（UTC RFC3339，注入二进制供关于页展示）
BUILD_TIME := $(or $(BUILD_TIME),$(shell bash scripts/get-build-time.sh 2>/dev/null || date -u '+%Y-%m-%dT%H:%M:%SZ'))
# Signing
LINUX_SIGNING_PASSPHRASE ?=
WINDOWS_SIGNING_PASSWORD ?=

# 默认目标
help: ## 显示帮助信息
	@echo "Kai 开发命令"
	@echo ""
	@grep -E '^[a-zA-Z0-9_-]+:.*## ' Makefile | sort | \
		sed -E 's/^([a-zA-Z0-9_-]+):.*## (.*)$$/\1|\2/' | \
		awk -F'|' '{printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'

# ==================== 开发工具 ====================

.PHONY: install sqlc i18n i18n-go i18n-frontend swift-build code-generate dev run

install: ## 安装前端依赖
	pnpm --dir $(FRONTEND_DIR) install

sqlc: ## 生成 sqlc 代码
	cd internal/historystore && sqlc generate
	cd internal/configstore && sqlc generate
	cd internal/httplogstore && sqlc generate

i18n: i18n-go i18n-frontend ## 合并所有 i18n 拆分文件到主文件

# 检测操作系统（Windows 用 cmd 脚本，*nix 用 sh 脚本）
ifeq ($(OS),Windows_NT)
  I18N_GO_CMD   = scripts\\merge-go-i18n.cmd
  I18N_FE_CMD   = scripts\\merge-frontend-i18n.cmd
else
  I18N_GO_CMD   = ./scripts/merge-go-i18n.sh
  I18N_FE_CMD   = ./scripts/merge-frontend-i18n.sh
endif

i18n-go: ## 合并 Go 后端 i18n 拆分文件
	$(I18N_GO_CMD)

i18n-frontend: ## 合并前端 i18n 拆分文件
	$(I18N_FE_CMD)

swift-build: ## 手动编译 Swift 桥接动态库（libkai_bridge.dylib，含翻译与辅助功能）
	cd pkg/swiftbridge/scripts && bash ./build.sh

code-generate: sqlc i18n swift-build ##  代码生成 sqlc i18n swift

dev: ## 运行 Wails 开发模式
	wails3-wake-cli govar set '$(WAKE_VERSION_FILE)' '$(WAKE_VERSION_SYMBOL)=0.0.0'
	wails3-wake-cli set build.ldflags="['$(WAILS3_LDFLAGS)']" --check
	wails3-wake-cli govar set 'internal/buildinfo/buildinfo.go' $(BUILDINFO_GOVARS)
	$(WAKE_ENV) wails3 dev -port $(PORT)

run: ## 正式构建并运行（注入 ldflags，版本保持 0.0.0）
	wails3-wake-cli govar set '$(WAKE_VERSION_FILE)' '$(WAKE_VERSION_SYMBOL)=0.0.0'
	wails3-wake-cli set build.ldflags="['$(WAILS3_LDFLAGS)']" --check
	$(WAKE_ENV) wails3 run

# ==================== 构建打包 ====================

build-frontend: ## 构建前端
	pnpm --dir $(FRONTEND_DIR) build

# ==================== Wake + GoReleaser 打包 ====================

# 主程序名（产物文件名一律以它开头）
APP_NAME ?= Kai

# Wake 开关：变量存在即启用，值为 0 或空字符串不会关闭。
WAKE_ENV ?= WAILS_EXP_USE_WAKE=1

# wails.yaml 里包含全部发布目标的 profile（向导生成的 setup 可直接用）。
WAKE_PROFILE ?= setup

# Wake 工作区根目录。
WAKE_BUILD_DIR ?= .wails/build

# 当前主机目标，由 go env 推导；可用 WAKE_HOST_TARGET=darwin/amd64 覆盖。
WAKE_HOST_TARGET ?= $(shell go env GOOS)/$(shell go env GOARCH)

# 本机打包格式：macOS 默认出 dmg；其他平台留空则只出可执行文件/应用包。
WAKE_HOST_FORMATS ?= $(if $(filter darwin,$(shell go env GOOS)),dmg)

# 与 wails.yaml 的 build.output 保持一致；GoReleaser 从这个目录取安装包。
WAKE_OUTPUT ?= bin

# 与 wails.yaml 的 project.version_file / project.version_symbol 保持一致。
WAKE_VERSION_FILE ?= internal/buildinfo/version.go
WAKE_VERSION_SYMBOL ?= Version

# ===== 版本变量块（原样复制，不要改）=====

# 版本信息（支持外部传入）：VERSION=v1.2.3 make goreleaser-release
# 注意：若本地存在形如 refs/tags/vX.Y.Z 的异常标签，git describe 会返回带路径前缀的
# 版本号（如 refs/tags/v0.0.32-...），此处统一剥离该前缀，避免污染产物名。
VERSION ?= $(shell v=$$(git describe --tags --always --dirty 2>/dev/null | sed 's|^refs/tags/||'); [ -n "$$v" ] && echo "$$v" || echo "dev")

# 构建时注入的版本名：流水线在 tag 创建前构建，用 GORELEASER_CURRENT_TAG 覆盖当前 tag；
# 本仓库的 tag 可能被 git describe 识别成 refs/tags/...，这里统一剥掉前缀。
GORELEASER_CURRENT_TAG = $(patsubst refs/tags/%,%,$(VERSION))

# RawVersion：去掉 tag 的 v 前缀，连字符原样保留。六种 tag 形态都在这里：
#   1.2.3 / 1.2.3-rc.1 / 1.2.3-beta.1 / 1.2.3-alpha.1 / 1.2.3-nightly.20260101 / 20260101123456
GORELEASER_RAW_VERSION = $(shell printf '%s' '$(GORELEASER_CURRENT_TAG)' | sed -E 's/^[vV]//')

# 额外注入的 VERSION，取值与 GORELEASER_CURRENT_TAG 一致。
GORELEASER_WAILS3_VERSION = $(GORELEASER_CURRENT_TAG)

# 传给 goreleaser 与版本脚本的环境变量（.Env 只认真实环境变量名）。
GORELEASER_ENV = GORELEASER_CURRENT_TAG='$(GORELEASER_CURRENT_TAG)' RAW_VERSION='$(GORELEASER_RAW_VERSION)' VERSION='$(GORELEASER_WAILS3_VERSION)' APP_NAME='$(APP_NAME)' WAKE_OUTPUT='$(WAKE_OUTPUT)' WAKE_PROFILE='$(WAKE_PROFILE)' WAKE_BUILD_DIR='$(WAKE_BUILD_DIR)'

# ===== 扩展点：注入参数 =====
# GORELEASER_EXTRA_ENV   以 KEY='value' 形式注入额外环境变量，同时作用于 goreleaser 与其 before hook。
# GORELEASER_EXTRA_ARGS  追加到 goreleaser 命令的 CLI 参数，如 --parallelism 4、额外 --skip。
# 注入 internal/buildinfo 的构建期变量：整串就是一个 -ldflags 参数，多个 -X 用空格分隔，
# 值里不要带空格和单引号；wake-build 会把它写成 build.ldflags 的单元素列表（Wake 要求数组）。
# REPO_SOURCE 由流水线传入（github / cnb），是升级源的唯一依据；为空时按 GitHub 源处理。
BUILDINFO_PKG = cnb.cool/dtapp/kai/internal/buildinfo
WAILS3_LDFLAGS ?= -X $(BUILDINFO_PKG).GithubToken=$(GITHUB_TOKEN) -X $(BUILDINFO_PKG).CnbToken=$(CNB_TOKEN) -X $(BUILDINFO_PKG).GitlabToken=$(GITLAB_TOKEN) -X $(BUILDINFO_PKG).GiteeToken=$(GITEE_TOKEN) -X $(BUILDINFO_PKG).RepoSource=$(REPO_SOURCE) -X $(BUILDINFO_PKG).PosthogToken=$(POSTHOG_TOKEN) -X $(BUILDINFO_PKG).PosthogProjectID=$(POSTHOG_PROJECT_ID) -X $(BUILDINFO_PKG).BuildTime=$(BUILD_TIME)
BUILDINFO_GOVARS = $(subst -X $(BUILDINFO_PKG).,,$(WAILS3_LDFLAGS))

GORELEASER_EXTRA_ENV ?=
GORELEASER_EXTRA_ARGS ?=

# ===== 打包目标 =====

.PHONY: wake-build wake-build-local wake-check wake-plan goreleaser-release goreleaser-snapshot goreleaser-single-release goreleaser-single-snapshot

# 流水线（.github/workflows / .cnb/workflows）都会显式传 CI=true；
WAKE_CHECKS ?= $(if $(filter true,$(CI)),0,1)

wake-check: ## 校验 wails.yaml 配置
	$(WAKE_ENV) wails3 config check

wake-plan: ## 只预览当前主机目标的构建计划（--plan，不改文件）
	@if [ "$(WAKE_CHECKS)" = "1" ]; then \
		$(WAKE_ENV) wails3 build '$(WAKE_PROFILE)' --plan; \
	else \
		$(WAKE_ENV) wails3 build --targets $(WAKE_HOST_TARGET) $(if $(WAKE_HOST_FORMATS),--formats $(WAKE_HOST_FORMATS)) --plan; \
	fi

# 只打包当前系统与架构，避开 setup profile 中其他平台的签名凭据校验。
wake-build-local: ## 打包当前主机目标（darwin/arm64 出 dmg），产物在 bin/
	$(WAKE_ENV) wails3 build --targets $(WAKE_HOST_TARGET) $(if $(WAKE_HOST_FORMATS),--formats $(WAKE_HOST_FORMATS))

# 1) 用 wails3-wake-cli 把版本写进 internal/buildinfo/version.go（wails.yaml 用 version_file / version_symbol 读取）；
# 2) 用 wails3-wake-cli 把 WAILS3_LDFLAGS 写进 build.ldflags（保留注释与顺序）；
# 3) Wake 编译并把安装包发布到 $(WAKE_OUTPUT)（聚合 profile 在 <os>-<arch>/ 下，单目标 profile 平铺）。
wake-build:
	wails3-wake-cli govar set '$(WAKE_VERSION_FILE)' '$(WAKE_VERSION_SYMBOL)=$(GORELEASER_RAW_VERSION)'
	@if [ -n '$(WAILS3_LDFLAGS)' ]; then \
		wails3-wake-cli set build.ldflags="['$(WAILS3_LDFLAGS)']" --check; \
	else \
		printf '%s\n' '没有 WAILS3_LDFLAGS，跳过 build.ldflags'; \
	fi
	$(WAKE_ENV) wails3 build '$(WAKE_PROFILE)'

# 快照构建（无需 tag）
goreleaser-snapshot: wake-build
	$(GORELEASER_ENV) $(GORELEASER_EXTRA_ENV) goreleaser release --snapshot --clean --skip=validate $(GORELEASER_EXTRA_ARGS)

# 发布构建（CI 需传 GORELEASER_CURRENT_TAG 或 VERSION）
goreleaser-release: wake-build
	$(GORELEASER_ENV) $(GORELEASER_EXTRA_ENV) goreleaser release --clean --skip=validate $(GORELEASER_EXTRA_ARGS)

# 单目标快照构建（配 WAKE_PROFILE=<os>-<arch> 与 .goreleaser-single.yaml）
goreleaser-single-snapshot: wake-build
	$(GORELEASER_ENV) $(GORELEASER_EXTRA_ENV) goreleaser release --snapshot --clean --skip=validate --config .goreleaser-single.yaml $(GORELEASER_EXTRA_ARGS)

# 单目标发布构建（CI 需传 WAKE_PROFILE 与 GORELEASER_CURRENT_TAG 或 VERSION）
goreleaser-single-release: wake-build
	$(GORELEASER_ENV) $(GORELEASER_EXTRA_ENV) goreleaser release --clean --skip=validate --config .goreleaser-single.yaml $(GORELEASER_EXTRA_ARGS)

# ==================== 其他 ====================

setup: deps ## 一键设置项目（默认执行）
	@echo "🎉 Project setup completed!"

.PHONY: deps
deps: deps-go deps-node ## 安装全部依赖
	@echo "[Deps] 完成。"

.PHONY: deps-go
deps-go: ## 安装全部 Go 依赖
	@echo "[Deps] 安装 Go 模块依赖..."
	go mod tidy
	go mod download

# --frozen-lockfile (冻结锁文件)
# --prefer-offline (优先使用离线缓存)
.PHONY: deps-node
deps-node: ## 安装全部前端依赖
	@echo "[Deps] 安装前端依赖..."
	pnpm --dir $(FRONTEND_DIR) install --frozen-lockfile --prefer-offline --registry=$(NPM_REGISTRY)

# --latest (无视版本限制，强制升最新)
.PHONY: update-deps
update-deps: update-deps-go update-deps-node ## 更新全部依赖
	@echo "[Deps] 完成。"

.PHONY: update-deps-go
update-deps-go: ## 更新全部 Go 依赖
	@echo "[Deps] 更新 Go 模块依赖..."
	go get -u ./...
	go mod tidy

# --latest (无视版本范围，强制升最新，并改写 package.json 的版本范围)
.PHONY: update-deps-node
update-deps-node: ## 更新全部前端依赖
	@echo "[Deps] 更新前端依赖..."
	pnpm --dir $(FRONTEND_DIR) update --latest --registry=$(NPM_REGISTRY)
	pnpm --dir $(FRONTEND_DIR) prune --registry=$(NPM_REGISTRY)

.PHONY: update-deps-pnpm
update-deps-pnpm: ## 更新 pnpm 自身的版本锁定（package.json 的 packageManager 字段）
	@echo "[Deps] 更新 pnpm 版本锁定..."
	@latest="$$(npm view pnpm version)"; \
	echo "[Deps] packageManager → pnpm@$${latest}"; \
	pnpm --dir $(FRONTEND_DIR) pkg set packageManager=pnpm@$${latest} --registry=$(NPM_REGISTRY)

.PHONY: deps-clean
deps-clean: ## 删除未使用的依赖：knip --fix 把它们从 package.json 摘掉，
	@echo "[Deps] 删除未使用的依赖..."
	pnpm --dir $(FRONTEND_DIR) run deps:clean
	pnpm --dir $(FRONTEND_DIR) install --lockfile-only --registry=$(NPM_REGISTRY)
	pnpm --dir $(FRONTEND_DIR) prune --registry=$(NPM_REGISTRY)

#####################
## 格式化 相关
#####################

UNAME_S := $(shell uname -s)

# 用 Apple 官方 swift-format 原地格式化 Swift 桥接层源码。
# 未安装时给出明确安装提示（brew install swift-format 或走 swift 工具链）。
format-swift: ## 格式化 Swift 桥接层源码（原地，需 swift-format，仅限 macOS）
ifeq ($(UNAME_S),Darwin)
	@command -v swift-format >/dev/null 2>&1 || { \
		echo "!! swift-format 未安装，请先安装："; \
		echo "   brew install swift-format"; \
		echo "   或确保 swift 工具链自带 swift-format 在 PATH 中"; \
		exit 1; }
	swift-format --in-place ./pkg/swiftbridge/internal/swift/*.swift
	@echo ">> swift format done"
else
	@echo ">> Skipping swift-format (non-macOS system)"
endif

.PHONY: format-go ## 格式化后端文件
format-go:
	@echo "[Format] 格式化后端文件 (GO)..."
	gofmt -w -s .
	go fmt ./...
	go fix ./...

.PHONY: format-node
format-node: ## 格式前端文件
	@echo "[Format] 格式化前端文件 (PNPM)..."
	pnpm --dir $(FRONTEND_DIR) format

.PHONY: format-yaml
format-yaml: ## 格式化 YAML 文件
	@bash scripts/format.sh yaml

.PHONY: format-json
format-json: ## 格式化严格 JSON 文件（gojq）
	@bash scripts/format.sh json

.PHONY: format-json5
format-json5: ## 格式化 JSON5 文件（jsonfmt，保留注释 / 无引号 key / 尾逗号）
	@bash scripts/format.sh json5

.PHONY: format-sql
format-sql: ## 格式化 SQL 文件
	@bash scripts/format.sh sql

.PHONY: format-markdown
format-markdown: ## 格式化 Markdown 文件
	@bash scripts/format.sh markdown

.PHONY: format-docker
format-docker: ## 格式化 Dockerfile 文件
	@bash scripts/format.sh docker

.PHONY: format-shell
format-shell: ## 格式化 Shell 脚本
	@bash scripts/format.sh shell

.PHONY: format
format: format-node format-go format-swift format-yaml format-json format-json5 format-sql format-markdown format-docker format-shell ## 格式化/修复项目

#####################
## 检查 / 测试 相关
#####################

# 统一定义构建命令
# CGO_ENABLED=0: 禁用 CGO，实现完全静态链接
# CGO_ENABLED=1: 启用 CGO，实现动态链接
LINT_ENV = CGO_ENABLED=0

# 定义 Lint 过程中需要激活的 Go Build Tags
LINT_TAGS = purego

# Go 静态检查扫描范围：排除 scripts/goreleaser（package-*.go 是三个独立 go run 脚本，
# 同目录都声明 package main，按 ./... 扫描会报 main/repeated 声明）。
GO_CHECK_SCAN = . ./internal/...

# Lint 扫描的目标平台，默认当前平台；CI 通过 LINT_PLATFORMS=... 覆盖为全平台
LINT_PLATFORMS ?= $(shell go env GOOS)/$(shell go env GOARCH)

# 逗号分隔 -> 空格分隔，由 make 展开后用 shell 默认 IFS 按词展开
comma := ,
LINT_PLATFORMS_SP = $(subst $(comma), ,$(LINT_PLATFORMS))

# check-go-build 的并发编译数（1 = 串行，>1 时同时编译多个平台）
GO_BUILD_JOBS ?= 1

# 判断 <工具> 是否可执行并把二进制路径写入 shell 变量 BIN（用法：$(call CHECK_GO_TOOL,golangci-lint)）：
# 优先 go tool <工具>，不可用则回退到 PATH 中的 <工具>；都不可用时 BIN 置空并提示跳过。
define CHECK_GO_TOOL
BIN=$$(go tool -n $(1) 2>/dev/null); \
if [ -z "$$BIN" ]; then \
	BIN=$$(command -v $(1) 2>/dev/null); \
fi; \
if [ -z "$$BIN" ]; then \
	echo "  -> $(1) 不可用，跳过"; \
fi
endef

# 校验 $$BIN 指向二进制的 Go 构建版本（用法：$(call CHECK_GO_TOOL_VERSION,golangci-lint)）：
# 低于 go.mod 要求 / 当前 Go 工具链时 BIN 置空并提示跳过；BIN 为空时不做处理。
define CHECK_GO_TOOL_VERSION
if [ -n "$$BIN" ]; then \
	REQ=$$(awk '$$1=="go"{print $$2; exit}' go.mod); \
	GO_VER=$$(go version | awk '{print $$3}' | sed 's/^go//'); \
	BIN_GO=$$(go version "$$BIN" 2>/dev/null | awk '{print $$2}' | sed 's/^go//'); \
	NEED=$$(printf '%s\n%s\n' "$$REQ" "$$GO_VER" | sort -V | tail -1); \
	if [ -z "$$BIN_GO" ] || [ "$$(printf '%s\n%s\n' "$$BIN_GO" "$$NEED" | sort -V | head -1)" != "$$NEED" ]; then \
		echo "  -> $(1) 版本不匹配 (built with go$${BIN_GO:-?}, 需要 go$$NEED)，跳过"; \
		BIN=""; \
	fi; \
fi
endef

# -printf=false 关闭 printf 分析，避免 i18n.T() 作日志 format 时触发错误
# .PHONY: check-go-vet
# check-go-vet: ## 运行 Go 静态检查
# 	@echo "[Check] -> 运行 Go vet 静态检查 (Tags: $(LINT_TAGS))..."
# 	$(LINT_ENV) go vet -tags=$(LINT_TAGS) -printf=false $(GO_CHECK_SCAN)

.PHONY: check-go-build
check-go-build: ## 运行 Go 构建检查（按 LINT_PLATFORMS 跨平台编译，不保留产物）
	@echo "[Check] -> 运行 Go 构建检查 (平台: $(LINT_PLATFORMS), Tags: $(LINT_TAGS), 并发: $(GO_BUILD_JOBS))..."
	@out=$$(mktemp -d); trap 'rm -rf "$$out"' EXIT; \
	printf '%s\n' $(LINT_PLATFORMS_SP) | OUT="$$out" xargs -P $(GO_BUILD_JOBS) -n 1 sh -c ' \
		os=$${1%%/*}; \
		arch=$${1#*/}; \
		echo "  -> $$os 平台 ($$arch)"; \
		mkdir -p "$$OUT/$$os/$$arch"; \
		$(LINT_ENV) GOOS=$$os GOARCH=$$arch go build -tags=$(LINT_TAGS) -o "$$OUT/$$os/$$arch/" $(GO_CHECK_SCAN) || exit 255 \
	' _ || exit 1

# 已移除 check-go-vet：go vet 由 golangci-lint 的 govet 覆盖，
# 因此 .golangci.yml 的 linters.enable 必须保留 govet。
.PHONY: check-go-lint
check-go-lint: ## 运行 Go lint 扫描
	@echo "[Check] -> 运行 Go lint 扫描 (平台: $(LINT_PLATFORMS), Tags: $(LINT_TAGS))..."
	@$(call CHECK_GO_TOOL,golangci-lint); $(call CHECK_GO_TOOL_VERSION,golangci-lint); \
	if [ -z "$$BIN" ]; then exit 0; fi; \
	for os_arch in $(LINT_PLATFORMS_SP); do \
		os=$${os_arch%%/*}; \
		arch=$${os_arch#*/}; \
		echo "  -> $$os 平台 ($$arch)"; \
		$(LINT_ENV) GOOS=$$os GOARCH=$$arch "$$BIN" fmt; \
		$(LINT_ENV) GOOS=$$os GOARCH=$$arch "$$BIN" run --build-tags $(LINT_TAGS) $(GO_CHECK_SCAN); \
	done

.PHONY: check-go-fix
check-go-fix: ## 运行 Go fix 问题
	@echo "[Check] -> 运行 Go fix 问题 (Tags: $(LINT_TAGS))..."
	@$(call CHECK_GO_TOOL,golangci-lint); $(call CHECK_GO_TOOL_VERSION,golangci-lint); \
	if [ -z "$$BIN" ]; then exit 0; fi; \
	$(LINT_ENV) "$$BIN" run --fix --build-tags $(LINT_TAGS) $(GO_CHECK_SCAN)

.PHONY: check-go-test
check-go-test: ## 运行 Go 单元测试
	@echo "[Check] -> 运行 Go 单元测试 (Tags: $(LINT_TAGS))..."
	$(LINT_ENV) go test -tags=$(LINT_TAGS) $(GO_COVER_TEST_FLAGS) $(GO_CHECK_SCAN)

.PHONY: check-go-vuln
check-go-vuln: ## 运行 Go 依赖漏洞检查
	@echo "[Check] -> 运行 Go 依赖漏洞检查 (Tags: $(LINT_TAGS))..."
	@$(call CHECK_GO_TOOL,govulncheck); $(call CHECK_GO_TOOL_VERSION,govulncheck); \
	if [ -z "$$BIN" ]; then exit 0; fi; \
	$(LINT_ENV) "$$BIN" -tags=$(LINT_TAGS) -scan=package -show verbose $(GO_CHECK_SCAN)

.PHONY: check-go
check-go: check-go-build check-go-lint check-go-fix check-go-test check-go-vuln ## 检查后端项目

# 「过时依赖」是否严格把关：
#   1 = 严格（本地默认）：pnpm outdated 发现过时依赖就让 make 失败
#   0 = 宽松（流水线默认）：只提示，不阻塞流水线
# 流水线（.github/workflows / .cnb/workflows）都会显式传 CI=true，此时默认走宽松；
# 需要在流水线里也严格时显式传参：make check STRICT_CHECKS=1
STRICT_CHECKS ?= $(if $(filter true,$(CI)),0,1)

.PHONY: check-node-install
check-node-install: ## 同步前端依赖 (确保环境一致)
	@echo "[Check] -> 同步前端依赖 (确保环境一致)..."
	pnpm --dir $(FRONTEND_DIR) install --frozen-lockfile --prefer-offline --registry=$(NPM_REGISTRY)

.PHONY: check-node-audit
check-node-audit: ## 检查前端安全漏洞 (仅高危阻断)
	@echo "[Check] -> 检查前端安全漏洞 (仅高危阻断)..."
	pnpm --dir $(FRONTEND_DIR) audit --production --audit-level high --registry=$(NPM_REGISTRY)

.PHONY: check-node-outdated
check-node-outdated: ## 检查前端过时依赖
	# pnpm outdated 只要存在过时依赖就返回 1（连 pnpm 自己这个 devDependency 也算），
	# 「有新版可用」不该卡住流水线：流水线里降级为提示，本地仍按 STRICT_CHECKS 失败。
	@echo "[Check] -> 检查前端过时依赖..."
	@if [ "$(STRICT_CHECKS)" = "1" ]; then \
		pnpm --dir $(FRONTEND_DIR) outdated --registry=$(NPM_REGISTRY) || exit 1; \
	else \
		pnpm --dir $(FRONTEND_DIR) outdated --registry=$(NPM_REGISTRY) || echo "  -> (宽松模式) 存在过时依赖，不阻塞流水线"; \
	fi

.PHONY: check-node-lint
check-node-lint: ## 运行前端 lint（TypeScript 类型检查 + oxlint）
	@echo "[Check] -> 运行前端 lint (类型检查 + oxlint)..."
	pnpm --dir $(FRONTEND_DIR) run lint

.PHONY: check-node-knip
check-node-knip: ## 检测前端未使用的依赖 (knip)
	@echo "[Check] -> 检测前端未使用的依赖 (knip)..."
	pnpm --dir $(FRONTEND_DIR) run lint:unused

.PHONY: check-node-vitest
check-node-vitest: ## 运行前端单元测试
	@echo "[Check] -> 运行前端单元测试..."
	pnpm --dir $(FRONTEND_DIR) exec vitest run

.PHONY: check-node
check-node: check-node-install check-node-audit check-node-outdated check-node-lint check-node-knip check-node-vitest ## 检查前端项目

.PHONY: check
check: check-node check-go ## 检查/测试项目

.PHONY: check-generate
check-generate: sqlc i18n ## 检查生成代码

#####################
## 更新 / 拉取 / 推送 相关
#####################

.PHONY: sync
sync: ## 按 GIT_REMOTE 顺序先全部拉取合并，再统一推送（保留本地未提交改动）
	@IFS=,; for r in $$GIT_REMOTE; do \
		git fetch "$$r" && git merge --ff-only "$$r/main" || exit 1; \
	done
	@IFS=,; for r in $$GIT_REMOTE; do git push "$$r" HEAD || exit 1; done
	@echo "同步完成！"

.PHONY: push
push: ## 推送到所有远程仓库
	@IFS=,; for r in $$GIT_REMOTE; do git push "$$r" HEAD || exit 1; done
	@echo "推送完成！"

.PHONY: push-force
push-force: ## 强制推送到所有远程仓库（忽略冲突）
	@IFS=,; for r in $$GIT_REMOTE; do git push --force "$$r" HEAD || exit 1; done
	@echo "强制推送完成！"

#####################
## 测试覆盖率 相关
#####################

# ── 清单配置：新增目录 / 生成代码只改这里，下面的命令不散落路径 ──────────────
# Go 扫描范围：业务代码全在 internal/ 下，main.go 只是可执行入口，不计入分母。
GO_COVER_SCAN = ./internal/...
# Go 排除目录（包路径前缀，空格分隔）。本项目 internal/ 下没有独立生成代码包
#（sqlc 产物与业务代码同包，无法按包前缀排除），需要时在此追加，如 /internal/ent。
GO_COVER_EXCLUDE =
# 关闭 vet 检查，加快测试与覆盖率统计速度
GO_COVER_TEST_FLAGS = -vet=off
# 覆盖率专用环境变量（与 LINT_ENV 独立）
GO_COVER_ENV = CGO_ENABLED=0
# 覆盖率专用 Go Build Tags（与 LINT_TAGS 独立）
GO_COVER_TAGS = purego

# 前端目录与产物（相对仓库根）
NODE_DIR = $(FRONTEND_DIR)
NODE_COVER_DIR = $(NODE_DIR)/coverage
NODE_COVER_LCOV = $(NODE_COVER_DIR)/lcov.info
NODE_JUNIT_XML = $(NODE_COVER_DIR)/junit.xml
# 前端扫描 / 排除清单（glob 相对 vitest root=frontend/，由 frontend/vitest.config.ts 读取）：
#   NODE_TEST_SCAN      测试用例
#   NODE_COVER_SCAN     计入覆盖率的源码
#   NODE_COVER_EXCLUDE  不计入的测试桩 / 类型声明
# 多个 glob 用空格分隔（不要用逗号，也不要用 {a,b} 花括号，会被拆分导致匹配不到文件）。
NODE_TEST_SCAN = src/**/*.test.ts
NODE_COVER_SCAN = src/**/*.ts src/**/*.svelte
NODE_COVER_EXCLUDE = src/test/** src/**/*.d.ts
NODE_VITEST_ENV = VITEST_TEST_INCLUDE="$(NODE_TEST_SCAN)" VITEST_COVER_INCLUDE="$(NODE_COVER_SCAN)" VITEST_COVER_EXCLUDE="$(NODE_COVER_EXCLUDE)"

# -coverpkg 只收「扫描范围内且不在排除列表」的包。用 $$(...) 让 go list 在配方执行时才跑，
# 避免任何 make 目标都触发一次包扫描；grep 参数由排除列表生成，加目录不用改命令。
# 排除列表为空时 grep 会因缺 pattern 报错，用 '^$$'（只匹配空行，实际不会过滤任何包）兜底。
GO_COVER_EXCLUDE_ARGS = $(if $(strip $(GO_COVER_EXCLUDE)),$(foreach d,$(GO_COVER_EXCLUDE),-e '$(d)'),-e '^$$')
GO_COVER_PKGS = $$($(GO_COVER_ENV) go list -tags=$(GO_COVER_TAGS) $(GO_COVER_SCAN) | grep -v $(GO_COVER_EXCLUDE_ARGS) | paste -sd, -)
GO_COVER_ARGS = $(GO_COVER_TEST_FLAGS) -coverpkg=$(GO_COVER_PKGS) -coverprofile=coverage.out $(GO_COVER_SCAN)

.PHONY: cover-go
cover-go: ## Go 覆盖率（golang 格式）→ coverage.out；CNB 的 testing:coverage 与 Codecov 都读这份
	@echo "[Coverage] Go 测试覆盖率 → coverage.out"
	$(GO_COVER_ENV) go test -tags=$(GO_COVER_TAGS) $(GO_COVER_ARGS)
	go tool cover -func=coverage.out

.PHONY: junit-go
junit-go: ## Go 覆盖率 + JUnit（Codecov Test Analytics 用），依赖 CI 镜像预装的 gotestsum
	@echo "[Coverage] Go 测试 → coverage.out + go-test-report.xml"
	$(GO_COVER_ENV) gotestsum --junitfile go-test-report.xml -- -tags=$(GO_COVER_TAGS) $(GO_COVER_ARGS)
	go tool cover -func=coverage.out

# gocover-cobertura 由统一 CI 镜像预装；-strict 让「包/模块信息缺失被静默跳过」直接失败。
.PHONY: cover-go-cobertura
cover-go-cobertura: cover-go ## Coveralls 的 golang parser 会把包前缀压成 basename，改用 Cobertura 保留完整 filename 路径
	@echo "[Coverage] coverage.out → coverage.xml（Cobertura）"
	gocover-cobertura -by-files -strict < coverage.out > coverage.xml

.PHONY: cover-node
cover-node: ## 前端覆盖率（Vitest v8）→ frontend/coverage/lcov.info
	@echo "[Coverage] 前端覆盖率 → $(NODE_COVER_LCOV)"
	$(NODE_VITEST_ENV) pnpm --dir $(NODE_DIR) exec vitest run --coverage

.PHONY: junit-node
junit-node: ## 前端 JUnit（Codecov Test Analytics 用）；outputFile 用绝对路径避开 vitest root 的相对路径歧义
	@echo "[Coverage] 前端 JUnit → $(NODE_JUNIT_XML)"
	@mkdir -p $(NODE_COVER_DIR)
	$(NODE_VITEST_ENV) pnpm --dir $(NODE_DIR) exec vitest run --reporter=junit --outputFile=$(CURDIR)/$(NODE_JUNIT_XML)

#####################
## 同步 相关
#####################

.PHONY: fetch-scripts
fetch-scripts: ## 同步 CI 模板脚本（缺失下载，sha256 不同则更新）
	@echo "[Scripts] 同步 CI 模板脚本..."
	sh scripts/ci/fetch-scripts.sh --with wails3

.PHONY: update-fetch-scripts
update-fetch-scripts: ## 更新 fetch-scripts.sh 自身（按 CI 平台自动选源）
	mkdir -p scripts/ci
	@platform=default; \
	if [ "$${GITHUB_ACTIONS:-}" = "true" ]; then \
		platform=github; \
	elif [ "$${CNB:-}" = "true" ]; then \
		platform=cnb; \
	fi; \
	case "$$platform" in \
		github) url='https://raw.githubusercontent.com/dtapps/ci-templates/main/scripts/ci/fetch-scripts.sh' ;; \
		*) url='https://cnb.cool/dtapp/ci-templates/-/git/raw/main/scripts/ci/fetch-scripts.sh' ;; \
	esac; \
	echo "[Scripts] 更新 fetch-scripts.sh 自身 (platform=$$platform, url=$$url)"; \
	curl -fsSL "$$url" -o scripts/ci/fetch-scripts.sh