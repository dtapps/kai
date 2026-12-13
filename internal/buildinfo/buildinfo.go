// Package buildinfo 暴露可通过 -ldflags -X 覆盖的构建期变量，并负责运行期目录规则与模式判断。
//
// 构建期注入变量（构建时间 / 开发标志 / 升级 token / 构建来源）集中在本包，
// 由 CI 通过 -ldflags -X cnb.cool/dtapp/kai/internal/buildinfo.xxx 注入，避免分散到 main 包；
// 版本号例外，见 version.go（wails.yaml 通过 version_file / version_symbol 读取）。
// 应用数据目录（数据根 / 数据库子目录 / 日志子目录）的拼接规则也集中在本包，
// 由 DataDir / DBDir / LogDir 提供，main 及其余代码只调用、不自行拼接。
package buildinfo

import "path/filepath"

// 以下变量由打包时注入：
//
//	-X cnb.cool/dtapp/kai/internal/buildinfo.BuildTime=2026-08-06T12:00:00Z
//	-X cnb.cool/dtapp/kai/internal/buildinfo.RepoSource=cnb
//	-X cnb.cool/dtapp/kai/internal/buildinfo.GithubToken=xxx
//	-X cnb.cool/dtapp/kai/internal/buildinfo.CnbToken=xxx
//	-X cnb.cool/dtapp/kai/internal/buildinfo.PosthogToken=phc_xxx
//	-X cnb.cool/dtapp/kai/internal/buildinfo.PosthogProjectID=12345
var (
	BuildTime = "unknown"
	// RepoSource 构建来源，标识当前二进制由哪个平台构建发布："github" / "cnb"。
	// 空字符串表示未注入（本地 dev），此时升级渠道回退到用户设置项。
	RepoSource = ""
	// 升级相关 token（GitHub 源 / CNB 镜像源）。本地 dev 未注入则为空，不影响运行。
	GithubToken = ""
	CnbToken    = ""
	// GitCommit 构建时注入的提交哈希（CI 通过 -ldflags 注入，本地为空）。
	GitCommit = ""
	// PosthogToken PostHog 项目公开 Token（客户端侧可接受暴露，用作 SDK 上报鉴权）。
	// 本地 dev 未注入则为空；analytics 包会据此 + 非 dev 构建 + 用户开关共同决定是否上报。
	PosthogToken = ""
	// PosthogProjectID PostHog 项目 ID（仅作元数据/分组标识，不参与 SDK 鉴权；可为空）。
	PosthogProjectID = ""
)

// IsDev 是否为开发模式：版本号仍是本地默认值 0.0.0（发布构建会写入真实版本）。
func IsDev() bool { return Version == "0.0.0" }

// IsCNB 当前二进制是否由 CNB 平台构建发布
func IsCNB() bool { return RepoSource == "cnb" }

// IsGitHub 当前二进制是否由 GitHub 平台构建发布
func IsGitHub() bool { return RepoSource == "github" }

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
