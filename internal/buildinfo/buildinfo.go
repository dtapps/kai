// Package buildinfo 暴露可通过 -ldflags -X 覆盖的构建期变量，并负责运行期目录规则与模式判断。
//
// 构建期注入变量（开发标志 / 升级 token / 构建来源）集中在本包，
// 由 CI 通过 -ldflags -X cnb.cool/dtapp/kai/internal/buildinfo.xxx 注入，避免分散到 main 包；
// 版本号例外，见 version.go（wails.yaml 通过 version_file / version_symbol 读取）。
// 应用数据目录（数据根 / 数据库子目录 / 日志子目录）的拼接规则也集中在本包，
// 由 DataDir / DBDir / LogDir 提供，main 及其余代码只调用、不自行拼接。
package buildinfo

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"
)

// AppName 应用名称。应用实例、应用菜单、关于对话框等处的展示统一引用本常量，
// 避免在 Go 代码里散落硬编码（i18n 文案中的同名展示仍由各语言 JSON 维护）。
const AppName = "Kai"

// 以下变量由打包时注入：
//
//	-X cnb.cool/dtapp/kai/internal/buildinfo.RepoSource=cnb
//	-X cnb.cool/dtapp/kai/internal/buildinfo.GithubToken=xxx
//	-X cnb.cool/dtapp/kai/internal/buildinfo.CnbToken=xxx
//	-X cnb.cool/dtapp/kai/internal/buildinfo.PosthogToken=phc_xxx
//	-X cnb.cool/dtapp/kai/internal/buildinfo.PosthogProjectID=12345
var (
	// RepoSource 构建来源，标识当前二进制由哪个平台构建发布："github" / "cnb"。
	// 空字符串表示未注入（本地 dev），此时升级渠道回退到用户设置项。
	RepoSource = ""
	// 升级相关 token（GitHub 源 / CNB 镜像源）。本地 dev 未注入则为空，不影响运行。
	GithubToken = ""
	CnbToken    = ""
	GitlabToken = ""
	GiteeToken  = ""
	// GitCommit 构建时注入的提交哈希（CI 通过 -ldflags 注入，本地为空）。
	GitCommit = ""
	// BuildTime 构建时注入的时间（RFC3339 UTC，CI 通过 -ldflags 注入，本地为空）。
	BuildTime = ""
	// PosthogToken PostHog 项目公开 Token（客户端侧可接受暴露，用作 SDK 上报鉴权）。
	// 本地 dev 未注入则为空；analytics 包会据此 + 非 dev 构建 + 用户开关共同决定是否上报。
	PosthogToken = ""
	// PosthogProjectID PostHog 项目 ID（仅作元数据/分组标识，不参与 SDK 鉴权；可为空）。
	PosthogProjectID = ""
)

// IsDev 是否为开发模式：版本号仍是本地默认值 0.0.0（发布构建会写入真实版本）。
func IsDev() bool { return Version == "0.0.0" }

// GoVersion 返回当前运行时使用的 Go 版本。
func GoVersion() string { return runtime.Version() }

// WailsVersion 返回链接进当前二进制的 Wails 框架版本（取自 Go 构建信息）。
func WailsVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return wailsVersion(info)
}

// wailsVersion 从 Go 构建信息的依赖列表中提取 Wails 版本，找不到返回空串。
func wailsVersion(info *debug.BuildInfo) string {
	if info == nil {
		return ""
	}
	for _, dep := range info.Deps {
		if dep.Path != "github.com/wailsapp/wails/v3" {
			continue
		}
		if dep.Replace != nil && dep.Replace.Version != "" {
			return dep.Replace.Version
		}
		return dep.Version
	}
	return ""
}

// GitRevision 返回构建提交：优先 ldflags 注入的 GitCommit，其次 Go 构建信息里的 vcs.revision。
func GitRevision() string {
	if GitCommit != "" {
		return GitCommit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
	}
	return ""
}

// BuildTimestamp 返回构建时间：优先 ldflags 注入的 BuildTime，其次 Go 构建信息里的 vcs.time，
// 最后回退为当前可执行文件的修改时间（本地开发或直接 go build 场景）。
func BuildTimestamp() string {
	if BuildTime != "" {
		return BuildTime
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.time" && s.Value != "" {
				return s.Value
			}
		}
	}
	if exe, err := os.Executable(); err == nil {
		if st, err := os.Stat(exe); err == nil {
			return st.ModTime().UTC().Format(time.RFC3339)
		}
	}
	return ""
}

// IsCNB 当前二进制是否由 CNB 平台构建发布
func IsCNB() bool { return RepoSource == "cnb" }

// IsGitHub 当前二进制是否由 GitHub 平台构建发布
func IsGitHub() bool { return RepoSource == "github" }

// IsGitLab 当前二进制是否由 GitLab 平台构建发布
func IsGitLab() bool { return RepoSource == "gitlab" }

// IsGitee 当前二进制是否由 Gitee 平台构建发布
func IsGitee() bool { return RepoSource == "gitee" }

// DataHome 返回数据根目录名（按模式切换，不含 home 前缀）
func DataHome() string {
	if IsDev() {
		return ".kai.dev"
	}
	return ".kai"
}

// DataDir 返回应用数据根目录：~/{.kai|.kai.dev}
func DataDir(homeDir string) string {
	return filepath.Join(homeDir, DataHome())
}

// DBDir 返回数据库存放目录：DataDir 下的 data/ 子目录（config.db / history.db / httplog.db）
func DBDir(homeDir string) string {
	return filepath.Join(DataDir(homeDir), "data")
}

// LogDir 返回日志存放目录：DataDir 下的 logs/ 子目录（kai.log / frontend.log / kai-bridge.log）
func LogDir(homeDir string) string {
	return filepath.Join(DataDir(homeDir), "logs")
}
