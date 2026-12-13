package updater

import (
	"log/slog"
	"net/http"
	"strings"

	"cnb.cool/dtapp/kai/internal/buildinfo"
	"cnb.cool/dtapp/kai/internal/i18n"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
)

const (
	// repoSlug 固定发布仓库，CNB 与 GitHub 同名（dtapp/kai）。
	repoSlug = "dtapps/kai"
	// checksumAsset 校验清单文件名，由发布流水线生成（含升级器载荷）。
	checksumAsset = "SHA256SUMS"
)

// New 按构建来源（RepoSource）选择更新源的 Provider。
// 构建期信息（Token / 构建时间 / Git 提交）统一从 buildinfo 读取，调用方只需提供 HTTP 客户端与通道开关。
// prerelease 为预发布通道开关的实时读取函数（读设置项 updater.prerelease），
// 每次检测时求值，使设置切换无需重启；不能用启动时的快照值。
func New(checkClient, downloadClient *http.Client, prerelease func() bool) (wailsupdater.Provider, error) {
	return newMirrorProvider(github.Config{
		Repository:    repoSlug,
		Token:         buildinfo.GithubToken,
		ChecksumAsset: checksumAsset,
		AssetMatcher:  matchUpdaterAsset,
	}, checkClient, downloadClient, buildinfo.BuildTime, buildinfo.GitCommit, buildinfo.CnbToken, prerelease)
}

// matchUpdaterAsset 自定义资源匹配：仅匹配升级器载荷（文件名以 updater- 开头）。
// 安装包（.dmg / -installer.exe / .deb / .rpm / .pkg.tar.zst / .msix）只用于首次安装，
// 不参与自更新；载荷由发布流水线从 Wake 工作区打包为单顶层条目
// （linux 为 .tar.gz，darwin / windows 为 .zip），
// 由 updater 下载、校验（SHA256SUMS）后替换自身。
// 平台与架构按 "-<os>-<arch>." 段精确匹配，避免子串误命中（如 -installer）。
func matchUpdaterAsset(req wailsupdater.CheckRequest, assets []github.ReleaseAsset) int {
	plat := strings.ToLower(req.Platform)
	arch := strings.ToLower(req.Arch)
	slog.Debug(i18n.T("log.updater_matcher_start", "Plat", plat, "Arch", arch, "Count", len(assets)))
	for i, a := range assets {
		name := strings.ToLower(a.Name)
		slog.Debug(i18n.T("log.updater_matcher_check", "Index", i, "Name", a.Name))
		if !strings.HasPrefix(name, "updater-") {
			slog.Debug(i18n.T("log.updater_matcher_skip_not_updater"))
			continue
		}
		if strings.HasSuffix(name, ".sig") || strings.HasSuffix(name, ".asc") || strings.HasSuffix(name, ".zsync") {
			slog.Debug(i18n.T("log.updater_matcher_skip_sig"))
			continue
		}
		if !strings.HasSuffix(name, ".zip") &&
			!strings.HasSuffix(name, ".tar.gz") &&
			!strings.HasSuffix(name, ".tgz") {
			slog.Debug(i18n.T("log.updater_matcher_skip_format"))
			continue
		}
		if plat != "" && arch != "" {
			if !strings.Contains(name, "-"+plat+"-"+arch+".") {
				slog.Debug(i18n.T("log.updater_matcher_skip_plat", "Plat", plat))
				continue
			}
		} else {
			if plat != "" && !strings.Contains(name, "-"+plat+"-") {
				slog.Debug(i18n.T("log.updater_matcher_skip_plat", "Plat", plat))
				continue
			}
			if arch != "" && !strings.Contains(name, "-"+arch+".") {
				slog.Debug(i18n.T("log.updater_matcher_skip_arch", "Arch", arch))
				continue
			}
		}
		slog.Debug(i18n.T("log.updater_matcher_hit", "Index", i, "Name", a.Name))
		return i
	}
	slog.Debug(i18n.T("log.updater_matcher_none"))
	return -1
}
