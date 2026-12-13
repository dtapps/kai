package updater

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cnb.cool/dtapp/kai/internal/buildinfo"
	"cnb.cool/dtapp/kai/internal/i18n"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
)

// 更新源完全由构建期注入的 RepoSource 决定（GitHub / CNB 产物各走自己的源，用户不可切换），
// 检测、下载与校验均不按界面语言分流。CNB 与 GitHub 各自独立，不跨源回退。

const (
	// cnbDownloadTpl：CNB 的 release 资源下载地址模板（仓库 dtapp/kai）。
	// 占位符：{tag} {file}
	cnbDownloadTpl = "https://cnb.cool/dtapp/kai/-/releases/download/{tag}/{file}"

	// cnbAPIBase：CNB OpenAPI 基地址（鉴权后按 tag 拉 release 元数据）。
	// 匿名访问返回 401，必须带 cnbToken（Authorization: Bearer）。仓库固定 dtapp/kai。
	cnbAPIBase = "https://api.cnb.cool"

	// dlStatsGitHubProxy：英文（GitHub）下载中转前缀（自建 dl-stats 服务）。
	// 规则：原始下载链接原样拼接其后（中间一个斜杠），GET 会被计数并跳转源站；
	// HEAD 与直接访问源站不计数。中转失败即回退到未拼接前缀的原始源站地址。
	dlStatsGitHubProxy = "https://dl-stats.dtapp.top/"

	// dlStatsCNBProxy：中文（CNB）下载中转前缀，规则同 dlStatsGitHubProxy。
	dlStatsCNBProxy = "https://dl-stats.dtapp.net/"
)

// 更新源标识。
const (
	sourceGitHub = "github"
	sourceCNB    = "cnb"
)

// mirrorProvider 包装 github.Provider，仅重写下载地址。
type mirrorProvider struct {
	checkClient *http.Client
	client      *http.Client

	// prerelease 控制是否提供 nightly 预发布更新（对应设置项 Prerelease）。
	// 以闭包形式持有：每次检测时实时读取设置，用户在设置中心/托盘切换后立即生效，
	// 无需重启应用（provider 在启动时只构建一次）。
	prerelease func() bool
	// repo / baseURL / githubToken 用于直接按 tag 拉取 nightly Release，
	// 绕过 github provider 内置的 semver「IsNewer」门槛（nightly 非合法 semver）。
	repo        string
	baseURL     string
	githubToken string
	// cnbToken 为 CNB 只读 Token（构建期 ldflags 注入，与 githubToken 同源），
	// 预留给「检测层走 CNB 鉴权 API」使用——CNB 匿名 API 返回 401，
	// 需带 Token 才能按 tag 拉取 nightly 元数据，使中文用户断 GitHub 也能检测更新。
	cnbToken string
	// assetMatcher 复用 github provider 的平台匹配逻辑。
	assetMatcher github.AssetMatcher
	// installedBuildTime 为本机已安装二进制的构建时间（ldflags 注入）。
	// nightly 时间对比直接用它对比「远端 SHA256SUMS 的 build_time」：
	// 远端 build_time 不晚于本机 installedBuildTime 即视为已是最新（跳过）。
	// 为空时（本地 dev 构建 / 未注入 ldflags）无法比对，nightly 检测直接跳过，避免循环更新。
	installedBuildTime string
	// installedGitCommit 为本机已安装二进制的 Git 提交（ldflags 注入，短 sha）。
	// nightly 优先用它对比「远端 SHA256SUMS 的 git_commit」：两者相等即同一份代码，
	// 直接跳过更新（每日重打同一 commit 不再频繁提示）；不等再退回到 build_time 对比。
	// 为空时（本地 dev 构建 / 未注入 ldflags）跳过 commit 比对，退化回时间对比。
	installedGitCommit string
}

// newMirrorProvider 基于 github.Config 创建按构建来源（RepoSource）选源的 Provider。
// checkClient 用于版本检测（带总超时，避免检测请求挂死）；
// downloadClient 用于下载升级包（不设总超时，避免大文件被中途掐断）。
// 两者都来自 network 包，复用全局 transport（UA 注入、代理、自定义 DNS）。
// installedBuildTime 为本机已安装二进制的构建时间（ldflags 注入），nightly 时间对比用它对比
// 远端 SHA256SUMS 的 build_time，为空时 nightly 检测直接跳过（无法比对，避免循环更新）。
// cnbToken 为 CNB 只读 Token（ldflags 注入），预留给检测层走 CNB 鉴权 API（CNB 匿名 API 返回 401）。
// installedGitCommit 为本机已安装二进制的 Git 提交（ldflags 注入），nightly 优先用它对比
// 远端 SHA256SUMS 的 git_commit，相等即同一份代码直接跳过（避免每日重打同 commit 频繁提示）。
// prerelease 为预发布通道开关的实时读取函数（读 settings.json 的 updater.prerelease），
// 每次检测时求值，使设置切换无需重启应用。
func newMirrorProvider(cfg github.Config, checkClient, downloadClient *http.Client, installedBuildTime string, installedGitCommit string, cnbToken string, prerelease func() bool) (*mirrorProvider, error) {
	// 内置 github provider 固定按「只看稳定版」构建：预发布检测完全由本包的 checkNightly
	// 负责（带 build_time / git_commit 对比）。若把 Prerelease 透给 github provider，
	// 稳定版分支也会把预发布当作候选，出现两套互斥的预发布语义且无法运行时切换。
	cfg.Prerelease = false
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	matcher := cfg.AssetMatcher
	if matcher == nil {
		matcher = github.DefaultAssetMatcher
	}
	return &mirrorProvider{
		checkClient:        checkClient,
		client:             downloadClient,
		prerelease:         prerelease,
		repo:               cfg.Repository,
		baseURL:            base,
		githubToken:        cfg.Token,
		cnbToken:           strings.TrimSpace(cnbToken),
		assetMatcher:       matcher,
		installedBuildTime: installedBuildTime,
		installedGitCommit: installedGitCommit,
	}, nil
}

// Name 实现 wailsupdater.Provider。
func (m *mirrorProvider) Name() string { return "github-cnb-mirror" }

// selectedSource 返回本次检测与下载使用的更新源。
//
// 渠道完全由构建期注入的 RepoSource 决定：CNB 产物只走 CNB 源，
// 其余（GitHub 产物 / 本地 dev 未注入）走 GitHub 源，不做跨源回退，用户不可切换。
func (m *mirrorProvider) selectedSource() string {
	if buildinfo.IsCNB() {
		return sourceCNB
	}
	return sourceGitHub
}

// preReleaseEnabled 实时判断是否启用预发布通道（读设置项 updater.prerelease）。
// 未注入读取函数时按关闭处理，避免 nil 调用。
func (m *mirrorProvider) preReleaseEnabled() bool {
	if m.prerelease == nil {
		return false
	}
	return m.prerelease()
}

// Check 按构建来源（RepoSource）选定的更新源检测版本，下载与校验也使用同一源。
func (m *mirrorProvider) Check(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	source := m.selectedSource()
	if source == sourceCNB && m.cnbToken == "" {
		// 渠道不可用：返回错误交给 updater 框架（StateError + EventError），
		// 由升级窗口展示「不可用」文案，不做 panic / 退出，避免 CNB 构建缺 token 时应用异常。
		return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_token_missing"))
	}
	if m.preReleaseEnabled() {
		// 优先提供 nightly 预发布；失败或无 nightly 时回退同一源的稳定版逻辑。
		if rel, err := m.checkNightly(ctx, req, source); err != nil {
			slog.Warn(i18n.T("log.updater_nightly_failed", "Error", err))
		} else if rel != nil {
			return rel, nil
		}
		// 回退：继续走下方稳定版检测逻辑。
	}

	if source == sourceCNB {
		return m.checkStableCNB(ctx, req)
	}

	cfg := github.Config{
		Repository:    m.repo,
		Token:         m.githubToken,
		BaseURL:       m.baseURL,
		AssetMatcher:  m.assetMatcher,
		ChecksumAsset: "SHA256SUMS",
		HTTPClient:    m.checkClient,
	}
	provider, err := github.New(cfg)
	if err != nil {
		return nil, err
	}
	return provider.Check(ctx, req)
}

func (m *mirrorProvider) checkStableCNB(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	rel, err := m.checkCNBRelease(ctx, "/dtapp/kai/-/releases/latest")
	if err != nil {
		return nil, err
	}
	return m.releaseFromCNB(ctx, req, rel, false)
}

func (m *mirrorProvider) checkCNBRelease(ctx context.Context, path string) (*cnbRelease, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, cnbAPIBase+path, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/vnd.cnb.api+json")
	if m.cnbToken != "" {
		httpReq.Header.Set("Authorization", "Bearer "+m.cnbToken)
	}

	resp, err := m.checkClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_api_error", "Status", resp.StatusCode, "Body", string(body)))
	}

	var rel cnbRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("log.updater_cnb_decode_error"), err)
	}
	return &rel, nil
}

func (m *mirrorProvider) releaseFromCNB(ctx context.Context, req wailsupdater.CheckRequest, rel *cnbRelease, prerelease bool) (*wailsupdater.Release, error) {
	if rel == nil || rel.Draft {
		return nil, nil
	}
	if !prerelease && !isNewerVersion(rel.TagName, req.CurrentVersion) {
		return nil, nil
	}
	assets := asReleaseAssetsCNB(rel.Assets)
	hashes := make([]string, len(rel.Assets))
	for i, a := range rel.Assets {
		hashes[i] = a.HashValue
	}
	out, err := m.buildRelease(ctx, req, rel.TagName, rel.Name, rel.Body, rel.HTMLURL, rel.Draft, rel.PublishedAt, assets, hashes, prerelease)
	if err != nil || out == nil {
		return out, err
	}
	out.Version = strings.TrimPrefix(rel.TagName, "v")
	out.Channel = "stable"
	if prerelease {
		out.Channel = "prerelease"
	}
	return out, nil
}

func isNewerVersion(remote, current string) bool {
	parse := func(v string) ([3]int64, bool) {
		var parts [3]int64
		v = strings.TrimPrefix(strings.TrimSpace(v), "v")
		core, _, _ := strings.Cut(v, "-")
		fields := strings.Split(core, ".")
		if len(fields) > len(parts) {
			return parts, false
		}
		for i, field := range fields {
			if field == "" {
				return parts, false
			}
			for _, c := range field {
				if c < '0' || c > '9' {
					return parts, false
				}
			}
			n, err := strconv.ParseInt(field, 10, 64)
			if err != nil {
				return parts, false
			}
			parts[i] = n
		}
		return parts, true
	}
	r, rok := parse(remote)
	c, cok := parse(current)
	return rok && cok && r != c && (r[0] > c[0] || r[0] == c[0] && (r[1] > c[1] || r[1] == c[1] && r[2] > c[2]))
}

// checkNightly 仅在页面配置的同一源内检测预发布，不跨源回退。
func (m *mirrorProvider) checkNightly(ctx context.Context, req wailsupdater.CheckRequest, source string) (*wailsupdater.Release, error) {
	if source == sourceCNB {
		return m.checkNightlyCNB(ctx, req)
	}
	return m.checkNightlyGitHub(ctx, req)
}

// checkNightlyGitHub 拉取 GitHub releases 列表，取发布时间最新的预发布 Release。
// kai 的预发布使用版本 tag（如 v0.2.8-rc.1），并非固定的 nightly tag，
// 因此不能按 tag 直取，必须列出 release 后挑选。
// 仅在 Prerelease=true 时调用。无可用预发布返回 (nil, nil)；网络错误返回 err。
func (m *mirrorProvider) checkNightlyGitHub(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	u := m.baseURL + "/repos/" + m.repo + "/releases?per_page=100"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	httpReq.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if m.githubToken != "" {
		httpReq.Header.Set("Authorization", "Bearer "+m.githubToken)
	}

	resp, err := m.checkClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		// 继续解析
	case http.StatusNotFound:
		// 尚无任何 release，回退稳定版。
		return nil, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%s", i18n.T("log.updater_github_api_error", "Status", resp.StatusCode, "Body", string(body)))
	}

	var list []ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("log.updater_github_decode_error"), err)
	}

	var newest *ghRelease
	for i := range list {
		r := &list[i]
		if r.Draft || !r.Prerelease {
			continue
		}
		if newest == nil || r.PublishedAt.After(newest.PublishedAt) {
			newest = r
		}
	}
	if newest == nil {
		return nil, nil
	}

	return m.buildRelease(ctx, req, newest.TagName, newest.Name, newest.Body, newest.HTMLURL, newest.Draft, newest.PublishedAt, asReleaseAssetsLocal(newest.Assets), nil, true)
}

// cnbReleaseListItem 是 CNB releases 列表接口的响应子集（不含 assets/hash）。
type cnbReleaseListItem struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Prerelease  bool      `json:"prerelease"`
	Draft       bool      `json:"draft"`
	PublishedAt time.Time `json:"published_at"`
}

// checkNightlyCNB 通过 CNB 鉴权 API 拉取预发布 Release（CNB 匿名 API 返回 401，
// 必须带 cnbToken）。kai 的预发布使用版本 tag（如 v0.2.8-rc.1），故先列 releases
// 取发布时间最新的预发布，再按 tag 拉详情（列表不含 assets）。
// CNB 资产自带 hash_value（sha256），可直接用于校验，无需 SHA256SUMS 侧车。
func (m *mirrorProvider) checkNightlyCNB(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	if m.cnbToken == "" {
		// 未配置 cnbToken：中文用户检测层仅用 CNB，无 token 即视为「无更新」。
		slog.Debug(i18n.T("log.updater_nightly_cnb_no_token"))
		return nil, nil
	}
	listURL := cnbAPIBase + "/dtapp/kai/-/releases?page=1&page_size=20"

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Accept", "application/vnd.cnb.api+json")
	httpReq.Header.Set("Authorization", "Bearer "+m.cnbToken)

	resp, err := m.checkClient.Do(httpReq)
	if err != nil {
		// CNB 网络不可达：视为「无更新」，仅告警便于排查。
		slog.Warn(i18n.T("log.updater_nightly_cnb_unreachable", "Error", err))
		return nil, nil
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		// 继续解析
	case http.StatusNotFound:
		// CNB 上尚无 release，视为无 nightly 更新。
		return nil, nil
	case http.StatusUnauthorized:
		// token 无效或无权限：告警后视为「无更新」。
		slog.Warn(i18n.T("log.updater_nightly_cnb_unauthorized"))
		return nil, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_api_error", "Status", resp.StatusCode, "Body", string(body)))
	}

	var list []cnbReleaseListItem
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("log.updater_cnb_decode_error"), err)
	}

	var newest *cnbReleaseListItem
	for i := range list {
		r := &list[i]
		if r.Draft || !r.Prerelease {
			continue
		}
		if newest == nil || r.PublishedAt.After(newest.PublishedAt) {
			newest = r
		}
	}
	if newest == nil {
		return nil, nil
	}
	tag := newest.TagName

	// 列表不含 assets/hash，按 tag 拉详情。
	detailURL := cnbAPIBase + "/dtapp/kai/-/releases/tags/" + tag
	detailReq, err := http.NewRequestWithContext(ctx, http.MethodGet, detailURL, nil)
	if err != nil {
		return nil, err
	}
	detailReq.Header.Set("Accept", "application/vnd.cnb.api+json")
	detailReq.Header.Set("Authorization", "Bearer "+m.cnbToken)

	detailResp, err := m.checkClient.Do(detailReq)
	if err != nil {
		slog.Warn(i18n.T("log.updater_nightly_cnb_unreachable", "Error", err))
		return nil, nil
	}
	defer detailResp.Body.Close()

	switch detailResp.StatusCode {
	case http.StatusOK:
		// 继续解析
	case http.StatusNotFound:
		return nil, nil
	case http.StatusUnauthorized:
		slog.Warn(i18n.T("log.updater_nightly_cnb_unauthorized"))
		return nil, nil
	default:
		body, _ := io.ReadAll(io.LimitReader(detailResp.Body, 4096))
		return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_api_error", "Status", detailResp.StatusCode, "Body", string(body)))
	}

	var rel cnbRelease
	if err := json.NewDecoder(detailResp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("log.updater_cnb_decode_error"), err)
	}

	// CNB 资产自带 hash_value（sha256），按索引对应传给 buildNightlyRelease。
	hashes := make([]string, len(rel.Assets))
	for i, a := range rel.Assets {
		hashes[i] = a.HashValue
	}
	return m.buildRelease(ctx, req, tag, rel.Name, rel.Body, rel.HTMLURL, rel.Draft, rel.PublishedAt, asReleaseAssetsCNB(rel.Assets), hashes, true)
}

// buildRelease 将 Release 元数据组装为 wailsupdater.Release，挑选匹配当前平台的资产。
// prerelease 为 true 时按构建时间/commit 判断是否需要更新；稳定版只比较版本号。
// assetHashes 与 assets 平行（按索引对应），为各资产自带的 sha256 摘要
// （CNB 提供；GitHub 路径传 nil），非空时优先用于校验，避免依赖 SHA256SUMS 侧车文件。
func (m *mirrorProvider) buildRelease(ctx context.Context, req wailsupdater.CheckRequest, tag, name, body, htmlURL string, draft bool, publishedAt time.Time, assets []github.ReleaseAsset, assetHashes []string, prerelease bool) (*wailsupdater.Release, error) {
	if draft {
		return nil, nil
	}
	idx := m.assetMatcher(req, assets)
	if idx < 0 || idx >= len(assets) {
		return nil, fmt.Errorf("%s", i18n.T("log.updater_nightly_no_asset", "Tag", tag, "Platform", req.Platform, "Arch", req.Arch))
	}
	picked := assets[idx]

	out := &wailsupdater.Release{
		// nightly 预发布版本号就是裸 "nightly"（窗口会自动拼 v 显示为 vnightly），
		// 不掺杂本机版本号，保持 nightly 语义独立。
		Version:     tag,
		Channel:     "prerelease",
		Name:        name,
		Notes:       body,
		PublishedAt: publishedAt,
		Artifact: wailsupdater.Artifact{
			Filename: picked.Name,
			Filetype: ftypeOfLocal(picked.Name),
			Size:     picked.Size,
			Platform: req.Platform,
			Arch:     req.Arch,
		},
		Metadata: map[string]any{
			"github.asset.contentType": picked.ContentType,
			"github.release.tag":       tag,
			"github.release.htmlURL":   htmlURL,
			"github.asset.url":         picked.URL,
		},
	}
	// 校验摘要：优先使用选中资产自带的 sha256 摘要（CNB 提供）；
	// 否则从 CNB 拉 SHA256SUMS 侧车文件，全失败则降级跳过校验。
	var inlineHash string
	if idx >= 0 && idx < len(assetHashes) {
		inlineHash = assetHashes[idx]
	}
	if inlineHash != "" {
		if digest, err := hex.DecodeString(inlineHash); err == nil {
			out.Verification = &wailsupdater.Verification{DigestAlgo: "sha256", Digest: digest}
		}
	}
	// 从 SHA256SUMS 注释行读取 build_time 与 git_commit：发布时写入的、带校验保障的基准，
	// 作为 nightly 对比的权威依据（与 releases API 的 published_at 无关）。
	// 旧版 SHA256SUMS 无这些行 → 对应零值 → commit 跳过比对、build_time 兜底。
	_, bt, remoteCommit, ok := m.fetchChecksumViaMirror(ctx, out, "SHA256SUMS")
	if !ok && out.Verification == nil {
		slog.Warn(i18n.T("log.updater_checksum_fetch_failed"))
	}
	if !prerelease {
		return out, nil
	}

	// 优先比对 Git 提交：仅当远端 commit 与本机已装 commit 都存在且相等时，
	// 判定为同一份代码直接跳过（每日重打同一 commit 不再频繁提示）。
	// 其余情况（commit 不等 / commit 缺失）一律退化到 build_time 对比，
	// 不在此处因 commit 缺失而短路跳过——避免 dev 构建或旧格式 SHA256SUMS 误判。
	localCommit := strings.TrimSpace(m.installedGitCommit)
	if remoteCommit != "" && localCommit != "" && remoteCommit == localCommit {
		slog.Debug(i18n.T("log.updater_nightly_same_commit", "Commit", localCommit))
		return nil, nil
	}

	// 本机已安装二进制的构建时间（ldflags 注入）。为空（dev 构建 / 未注入）则无法比对，
	// 直接跳过，避免「每次都当新版本」的循环更新。
	localBuildTime := m.parseInstalled()
	if localBuildTime.IsZero() {
		slog.Debug(i18n.T("log.updater_nightly_no_local_build_time"))
		return nil, nil
	}
	// 远端 nightly 的 build_time 不晚于本机已装 build_time → 已是最新，跳过。
	if bt.IsZero() {
		// 旧格式 / 解析失败：无法获得可靠 build_time，nightly 不提示更新，避免误判或循环。
		slog.Debug(i18n.T("log.updater_nightly_no_build_time"))
		return nil, nil
	}
	if !bt.After(localBuildTime) {
		slog.Debug(i18n.T("log.updater_nightly_skipped", "PublishedAt", bt.Format(time.RFC3339), "BuildTime", localBuildTime.Format(time.RFC3339)))
		return nil, nil
	}

	// 以 SHA256SUMS 的 build_time 作为发布时间（前端展示 / 日志统一语义）。
	out.PublishedAt = bt
	return out, nil
}

// cnbRelease / cnbReleaseAsset 是 CNB releases API 响应的最小子集。
// 与 GitHub 结构基本一致，但 asset.id 为字符串、且资产自带 hash_value（sha256）。
type cnbRelease struct {
	TagName     string            `json:"tag_name"`
	Name        string            `json:"name"`
	Body        string            `json:"body"`
	Prerelease  bool              `json:"prerelease"`
	Draft       bool              `json:"draft"`
	PublishedAt time.Time         `json:"published_at"`
	HTMLURL     string            `json:"html_url"`
	Assets      []cnbReleaseAsset `json:"assets"`
}

type cnbReleaseAsset struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	ContentType        string `json:"content_type"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
	HashAlgo           string `json:"hash_algo"`
	HashValue          string `json:"hash_value"`
}

// asReleaseAssetsCNB 将 CNB 资产列表转为 github.ReleaseAsset（字段兼容）。
func asReleaseAssetsCNB(assets []cnbReleaseAsset) []github.ReleaseAsset {
	out := make([]github.ReleaseAsset, len(assets))
	for i, a := range assets {
		out[i] = github.ReleaseAsset{
			Name:        a.Name,
			ContentType: a.ContentType,
			Size:        a.Size,
			URL:         a.BrowserDownloadURL,
		}
	}
	return out
}

// parseInstalled 解析本机构建时间（ldflags 注入的 ISO 8601 字符串）。
func (m *mirrorProvider) parseInstalled() time.Time {
	s := strings.TrimSpace(m.installedBuildTime)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z07:00", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ghRelease / ghReleaseAsset 是 GitHub releases API 响应的最小子集，
// 用于直接按 tag 拉取 nightly 预发布（provider 内部结构体未导出，此处自建模）。
type ghRelease struct {
	TagName     string           `json:"tag_name"`
	Name        string           `json:"name"`
	Body        string           `json:"body"`
	Prerelease  bool             `json:"prerelease"`
	Draft       bool             `json:"draft"`
	PublishedAt time.Time        `json:"published_at"`
	HTMLURL     string           `json:"html_url"`
	Assets      []ghReleaseAsset `json:"assets"`
}

type ghReleaseAsset struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	ContentType        string `json:"content_type"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

func asReleaseAssetsLocal(assets []ghReleaseAsset) []github.ReleaseAsset {
	out := make([]github.ReleaseAsset, len(assets))
	for i, a := range assets {
		out[i] = github.ReleaseAsset{
			Name:        a.Name,
			ContentType: a.ContentType,
			Size:        a.Size,
			URL:         a.BrowserDownloadURL,
		}
	}
	return out
}

func ftypeOfLocal(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return strings.ToLower(name[i+1:])
	}
	return ""
}

func isGitHubURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && (parsed.Hostname() == "github.com" || strings.HasSuffix(parsed.Hostname(), ".github.com") || parsed.Hostname() == "objects.githubusercontent.com")
}

// Download 实现 wailsupdater.Provider：按选定源下载，仅在同一源内重试中转地址。
func (m *mirrorProvider) Download(ctx context.Context, rel *wailsupdater.Release, dst io.Writer, onProgress func(written, total int64)) error {
	if rel == nil || rel.Metadata == nil {
		return fmt.Errorf("%s", i18n.T("log.updater_release_missing_metadata"))
	}

	tag, _ := rel.Metadata["github.release.tag"].(string)
	file := rel.Artifact.Filename

	// 候选下载地址：先试 dl-stats 中转（计数），失败回退未拼接前缀的原始源站。
	type candidate struct {
		source string
		url    string
	}
	var candidates []candidate

	if m.selectedSource() == sourceGitHub {
		ghURL, _ := rel.Metadata["github.asset.url"].(string)
		if ghURL == "" && tag != "" && m.repo != "" {
			ghURL = fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", m.repo, tag, file)
		}
		if !isGitHubURL(ghURL) {
			return fmt.Errorf("%s", i18n.T("log.updater_release_missing_metadata"))
		}
		candidates = append(candidates,
			candidate{"dl-stats(github)", dlStatsGitHubProxy + ghURL},
			candidate{"github", ghURL},
		)
	} else {
		if u := m.buildURL(cnbDownloadTpl, tag, file); u != "" {
			candidates = append(candidates,
				candidate{"dl-stats(cnb)", dlStatsCNBProxy + u},
				candidate{"cnb", u},
			)
		}
	}

	// errUpdaterDstWrite 表示写入框架提供的目标流失败。此时 dst 中可能已有半包数据，
	// 且框架在同一条流上叠加了 sha256，无法回退，必须终止而不是切换到下一个源。
	for _, c := range candidates {
		slog.Debug(i18n.T("log.updater_source_download", "Source", c.source, "URL", c.url))
		if err := m.downloadFrom(ctx, c.url, rel, dst, onProgress); err != nil {
			slog.Warn(i18n.T("log.updater_source_failed", "Source", c.source, "Error", err))
			if errors.Is(err, errUpdaterDstWrite) {
				return err
			}
			continue
		}
		return nil
	}
	// 所有下载源均失败。
	return fmt.Errorf("%s", i18n.T("log.updater_download_all_failed"))
}

// buildURL 将模板中的占位符替换为实际值。
func (m *mirrorProvider) buildURL(tpl, tag, file string) string {
	if tag == "" || file == "" {
		return ""
	}
	u := strings.ReplaceAll(tpl, "{tag}", tag)
	u = strings.ReplaceAll(u, "{file}", file)
	return u
}

// errUpdaterDstWrite 表示写入框架目标流失败（不可重试，见 Download）。
var errUpdaterDstWrite = errors.New("write update artifact to destination")

// downloadFrom 从指定 URL 下载到临时文件，整包校验通过后再一次性写入 dst。
//
// 不能直接流式写 dst：框架传入的 dst 是同一条 MultiWriter（目标文件 + sha256），
// 写入后既不能 Seek 也无法回退哈希状态，一旦某个源中途失败，回退到下一个源
// 就会把所有字节追加在一起，最终文件损坏、摘要必然不符（甚至在校验信息缺失时
// 直接安装坏包）。先落临时文件可保证 dst 只会收到一份完整数据。
func (m *mirrorProvider) downloadFrom(ctx context.Context, urlStr string, rel *wailsupdater.Release, dst io.Writer, onProgress func(written, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s", i18n.T("log.updater_http_status", "Status", resp.StatusCode))
	}

	tmp, err := os.CreateTemp("", "kai-update-*.part")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	expected := rel.Artifact.Size
	total := expected
	if total == 0 && resp.ContentLength > 0 {
		total = resp.ContentLength
	}
	written, err := io.Copy(tmp, &countingReader{r: resp.Body, onRead: func(n int64) {
		if onProgress != nil {
			onProgress(n, total)
		}
	}})
	if err != nil {
		return err
	}
	// 大小校验：期望大小已知且不符（多半是错误页/重定向页），回退下一源。
	if expected > 0 && written != expected {
		return fmt.Errorf("%s", i18n.T("log.updater_download_size_mismatch", "Expected", expected, "Actual", written))
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	// 只有整包下载成功后才写 dst，保证多源重试不会污染框架侧文件与哈希。
	if _, err := io.Copy(dst, tmp); err != nil {
		return fmt.Errorf("%w: %w", errUpdaterDstWrite, err)
	}
	return nil
}

// countingReader 统计已读字节并回调进度。
type countingReader struct {
	r      io.Reader
	read   int64
	onRead func(delta int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.read += int64(n)
		if c.onRead != nil {
			c.onRead(c.read)
		}
	}
	return n, err
}

// fetchChecksumViaMirror 按页面配置的单一源拉取校验侧车文件（如 SHA256SUMS）。
//
// 解析出目标资产（rel.Artifact.Filename）的 sha256 摘要，并同时读取 SHA256SUMS 注释行中
// 发布的 build_time 与 git_commit（均由 CI 写入，作为 nightly 对比的权威基准）。
// 返回 (摘要, build_time, git_commit, 是否成功)；build_time / git_commit 解析失败时为
// 零值（time.Time{} / 空串），调用方忽略。
func (m *mirrorProvider) fetchChecksumViaMirror(ctx context.Context, rel *wailsupdater.Release, sidecar string) ([]byte, time.Time, string, bool) {
	// 兜底：rel 缺失不应 panic（否则会拖垮主进程）。
	// 注意：不能因 rel.Metadata == nil 直接失败——nightly 路径的 out 是手工构造的。
	// 这里统一用 Metadata["github.release.tag"]，取不到时再回退 rel.Version（稳定版 tag 即发布版本号）。
	if rel == nil {
		slog.Warn(i18n.T("log.updater_checksum_fetch_failed"))
		return nil, time.Time{}, "", false
	}
	tag, _ := rel.Metadata["github.release.tag"].(string)
	if tag == "" {
		tag = rel.Version
	}
	target := rel.Artifact.Filename

	var urls []string
	if m.selectedSource() == sourceGitHub {
		// GitHub：官方资产 URL 目录替换 / 标准仓库地址。
		if ghURL, _ := rel.Metadata["github.asset.url"].(string); isGitHubURL(ghURL) {
			if idx := strings.LastIndex(ghURL, "/"); idx >= 0 {
				urls = append(urls, ghURL[:idx+1]+sidecar)
			}
		}
		if tag != "" && m.repo != "" {
			urls = append(urls, fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", m.repo, tag, sidecar))
		}
	} else {
		if tag != "" {
			if u := m.buildURL(cnbDownloadTpl, tag, sidecar); u != "" {
				urls = append(urls, u)
			}
		}
	}
	if len(urls) == 0 {
		// 既无 tag 也无资产 URL，无法拼出任何 CNB 地址，明确记录原因而非静默失败。
		slog.Warn(i18n.T("log.updater_checksum_no_url", "Tag", tag))
		return nil, time.Time{}, "", false
	}

	for _, u := range urls {
		slog.Debug(i18n.T("log.updater_checksum_download", "URL", u))
		body, err := m.fetchText(ctx, u)
		if err != nil {
			slog.Warn(i18n.T("log.updater_checksum_source_failed", "URL", u, "Error", err))
			continue
		}
		digest, ok := parseChecksumLine(string(body), target)
		if !ok {
			slog.Warn(i18n.T("log.updater_checksum_parse_failed", "URL", u, "Target", target))
			continue
		}
		// 同时从 SHA256SUMS 的注释行读取发布时写入的 build_time 与 git_commit，
		// 作为 nightly 对比的权威基准（带校验、可靠，不依赖 releases API）。
		bt := parseChecksumBuildTime(string(body))
		commit := parseChecksumGitCommit(string(body))
		return digest, bt, commit, true
	}
	return nil, time.Time{}, "", false
}

// fetchText 使用带总超时的检测客户端拉取校验侧车文件。
func (m *mirrorProvider) fetchText(ctx context.Context, urlStr string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := m.checkClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s", i18n.T("log.updater_http_status", "Status", resp.StatusCode))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// parseChecksumLine 从 sha256sum 风格的清单中提取 target 的摘要。
// 每行格式为 "<hex-digest>  <filename>"，文件名按 base name 比较，
// 容忍 sha256sum --binary 在文件名前加的 "*" 标记。
func parseChecksumLine(body, target string) ([]byte, bool) {
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[len(fields)-1], "*")
		if filepath.Base(name) == target || name == target {
			if digest, err := hex.DecodeString(fields[0]); err == nil {
				return digest, true
			}
		}
	}
	return nil, false
}

// parseChecksumBuildTime 从 sha256sum 风格的清单注释行中读取发布时写入的 build_time。
// CI 生成 SHA256SUMS 时需追加一行：# build_time=2006-01-02T15:04:05Z（UTC，RFC3339）。
// 该时间作为 nightly 版本时间对比的权威基准（带校验保障，不依赖 releases API 的 published_at）。
// 未找到或解析失败返回 time.Time{}。
func parseChecksumBuildTime(body string) time.Time {
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") {
			continue
		}
		kv := strings.TrimSpace(strings.TrimPrefix(line, "#"))
		// 容忍 "# build_time=xxx" 或 "#build_time=xxx"（= 前后可有空格）。
		if !strings.HasPrefix(kv, "build_time") {
			continue
		}
		rest := strings.TrimPrefix(kv, "build_time")
		rest = strings.TrimPrefix(rest, "=")
		rest = strings.TrimSpace(rest)
		if t, err := time.Parse(time.RFC3339, rest); err == nil {
			return t
		}
		// 容忍带空格/换行的其它写法，再试一次去引号。
		if t, err := time.Parse(time.RFC3339, strings.Trim(rest, `"`)); err == nil {
			return t
		}
	}
	return time.Time{}
}

// parseChecksumGitCommit 从 sha256sum 风格的清单注释行中读取发布时写入的 git_commit（短 sha）。
// CI 生成 SHA256SUMS 时需追加一行：# git_commit=abc1234。
// 该提交作为 nightly 版本对比的优先判据（与 build_time 相比，能精确区分「代码是否变化」，
// 避免每日重打同一 commit 时因时间单调递增而被反复提示更新）。
// 未找到或解析失败返回空串（调用方退化回 build_time 对比）。
func parseChecksumGitCommit(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") {
			continue
		}
		kv := strings.TrimSpace(strings.TrimPrefix(line, "#"))
		// 容忍 "# git_commit=xxx" 或 "#git_commit=xxx"（= 前后可有空格）。
		if !strings.HasPrefix(kv, "git_commit") {
			continue
		}
		rest := strings.TrimPrefix(kv, "git_commit")
		rest = strings.TrimPrefix(rest, "=")
		rest = strings.TrimSpace(rest)
		// 只保留合法的十六进制提交串（短 sha，≤40 位），其它写法视为无效。
		rest = strings.Trim(rest, `"`)
		if rest != "" && len(rest) <= 40 && isHex(rest) {
			return rest
		}
	}
	return ""
}

// isHex 判断字符串是否全为十六进制字符。
func isHex(s string) bool {
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}
