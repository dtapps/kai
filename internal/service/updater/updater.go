package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cnb.cool/cnb/sdk/go-cnb/cnb"
	cnbapi "cnb.cool/cnb/sdk/go-cnb/cnb/types/api"
	"cnb.cool/dtapp/kai/internal/buildinfo"
	"cnb.cool/dtapp/kai/internal/i18n"
	giteeadapter "gitee.com/sdk/golang-sdk-v5/adapter"
	giteeclient "gitee.com/sdk/golang-sdk-v5/client"
	giteerepositories "gitee.com/sdk/golang-sdk-v5/client/repositories"
	giteemodels "gitee.com/sdk/golang-sdk-v5/models"
	githubsdk "github.com/google/go-github/v93/github"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
	gitlab "gitlab.com/gitlab-org/api/client-go/v3"
	"golang.org/x/mod/semver"
)

// 更新源完全由构建期注入的 RepoSource 决定（GitHub / CNB 产物各走自己的源，用户不可切换），
// 检测、下载与校验均不按界面语言分流。CNB 与 GitHub 各自独立，不跨源回退。

const (
	// cnbDownloadTpl：CNB 的 release 资源下载地址模板（仓库 dtapp/kai）。
	// 占位符：{tag} {file}
	cnbDownloadTpl = "https://cnb.cool/dtapp/kai/-/releases/download/{tag}/{file}"

	// cnbAPIBase：CNB OpenAPI 基地址（SDK 使用，必须带尾斜杠）。
	// 匿名访问返回 401，必须带 cnbToken 鉴权。
	cnbAPIBase = "https://api.cnb.cool/"

	// cnbRepoSlug：CNB 仓库路径（CNB 组织名为 dtapp，与 GitHub 的 dtapps 不同）。
	cnbRepoSlug = "dtapp/kai"

	// dlStatsProxy：下载中转前缀（自建 dl-stats 服务），GitHub / CNB / GitLab 共用。
	// 规则：原始下载链接原样拼接其后（中间一个斜杠），GET 会被计数并跳转源站；
	// HEAD 与直接访问源站不计数。
	dlStatsProxy = "https://dl-stats.dtapp.net/"

	// gitlabAPIBase：GitLab SDK 服务根地址（SDK 自动追加 api/v4/）。
	gitlabAPIBase = "https://gitlab.com/"

	// gitlabRepoSlug：GitLab 仓库路径。
	gitlabRepoSlug = "dtapps/kai"

	// giteeRepoSlug：Gitee 仓库路径。
	giteeRepoSlug = "dtapps/kai"
)

// 更新源标识。
const (
	sourceGitHub = "github"
	sourceCNB    = "cnb"
	sourceGitLab = "gitlab"
	sourceGitee  = "gitee"

	// updaterBranch 只接受以 main 分支为发布目标的 Release。
	// GitHub target_commitish 可能是分支名也可能是提交 SHA，CNB tag_commitish 始终是 SHA，
	// 因此不能直接比较字段值，需通过 compare 接口校验提交是否属于该分支。
	updaterBranch = "main"
)

// mirrorProvider 包装 github.Provider，仅重写下载地址。
type mirrorProvider struct {
	checkClient *http.Client
	client      *http.Client

	// prerelease 控制预发布（rc/beta/nightly 等 semver 预发布）是否参与版本候选。
	// 以闭包形式持有：每次检测时实时读取设置，用户在设置中心/托盘切换后立即生效，
	// 无需重启应用（provider 在启动时只构建一次）。
	prerelease func() bool
	// repo / baseURL / githubToken 用于 GitHub SDK 检测。
	repo        string
	baseURL     string
	githubToken string
	// cnbToken 为 CNB 只读 Token（构建期 ldflags 注入，与 githubToken 同源）。
	// CNB 匿名 API 返回 401，需带 Token 才能拉取 Release 元数据。
	cnbToken string
	// gitlabToken / gitlabBaseURL 用于 GitLab SDK 检测（公开仓库可不带 Token）。
	gitlabToken   string
	gitlabBaseURL string
	// giteeToken 用于 Gitee SDK 检测（公开仓库可不带 Token）。
	giteeToken string
	// assetMatcher 复用 github provider 的平台匹配逻辑。
	assetMatcher github.AssetMatcher
	// devNoInstall 为 true 时 Download 照常下载并校验一致性，但以错误结束、不进入安装。
	// 【临时】仅开发版本（buildinfo.IsDev，Version 为 0.0.0）置为 true：检查更新、下载、
	// 一致性校验全部照常，只在最后报错停住，避免本地测试时把开发版替换成发布版。
	// 测试完成后连同 Download 内的 devDigest 分支与 devNoInstallError 一并删除。
	devNoInstall bool
}

// newMirrorProvider 基于 github.Config 创建按构建来源（RepoSource）选源的 Provider。
// checkClient 用于版本检测（带总超时，避免检测请求挂死）；
// downloadClient 用于下载升级包（不设总超时，避免大文件被中途掐断）。
// 两者都来自 network 包，复用全局 transport（UA 注入、代理、自定义 DNS）。
// prerelease 为预发布通道开关的实时读取函数（读 settings.json 的 updater.prerelease），
// 每次检测时求值，使设置切换无需重启应用。
func newMirrorProvider(cfg github.Config, checkClient, downloadClient *http.Client, cnbToken, gitlabToken, giteeToken string, prerelease func() bool) (*mirrorProvider, error) {
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	matcher := cfg.AssetMatcher
	if matcher == nil {
		matcher = github.DefaultAssetMatcher
	}
	return &mirrorProvider{
		checkClient:   checkClient,
		client:        downloadClient,
		prerelease:    prerelease,
		repo:          cfg.Repository,
		baseURL:       base,
		githubToken:   cfg.Token,
		cnbToken:      strings.TrimSpace(cnbToken),
		gitlabToken:   strings.TrimSpace(gitlabToken),
		gitlabBaseURL: gitlabAPIBase,
		giteeToken:    strings.TrimSpace(giteeToken),
		assetMatcher:  matcher,
		devNoInstall:  buildinfo.IsDev(),
	}, nil
}

// Name 实现 wailsupdater.Provider。
func (m *mirrorProvider) Name() string { return "github-cnb-mirror" }

// selectedSource 返回本次检测与下载使用的更新源。
//
// 渠道完全由构建期注入的 RepoSource 决定：CNB 产物只走 CNB 源，
// 其余（GitHub 产物 / 本地 dev 未注入）走 GitHub 源，不做跨源回退，用户不可切换。
func (m *mirrorProvider) selectedSource() string {
	if buildinfo.IsGitee() {
		return sourceGitee
	}
	if buildinfo.IsGitLab() {
		return sourceGitLab
	}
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
// 版本新旧统一按 semver 比较（含 rc/beta/nightly 等合法 semver 预发布，
// 预发布开关控制其是否参与候选），不依赖 SHA256SUMS 注释行等构建元数据。
func (m *mirrorProvider) Check(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	source := m.selectedSource()
	slog.Info(i18n.T("log.updater_source_selected", "RepoSource", buildinfo.RepoSource, "Source", source))
	if source == sourceCNB && m.cnbToken == "" {
		// 渠道不可用：返回错误交给 updater 框架（StateError + EventError），
		// 由升级窗口展示「不可用」文案，不做 panic / 退出，避免 CNB 构建缺 token 时应用异常。
		return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_token_missing"))
	}

	if source == sourceCNB {
		return m.checkStableCNB(ctx, req)
	}
	if source == sourceGitLab {
		return m.checkStableGitLab(ctx, req)
	}
	if source == sourceGitee {
		return m.checkStableGitee(ctx, req)
	}
	return m.checkStableGitHub(ctx, req)
}

// checkStableGitHub 稳定版 / semver 预发布检测：
//   - 只接受属于 main 分支的 Release（target_commitish 可能是分支名或 SHA，
//     通过 compare 接口校验提交是否属于 main）；
//   - 预发布开关关闭 → 仅稳定版参与候选；打开 → rc/beta/nightly 等 semver 预发布也参与；
//   - 候选取 semver 最高且大于当前版本的非草稿项，纯 semver 比较。
//
// 稳定版也走 ListReleases 而非 releases/latest：后者按 GitHub 标记的 latest 返回，
// 若该 Release 非 main 分支会直接漏选更低的 main 版本，违反"只用 main"的约束。
func (m *mirrorProvider) checkStableGitHub(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	client, err := m.newGitHubClient()
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(m.repo, "/")

	list, resp, err := client.Repositories.ListReleases(ctx, owner, name, &githubsdk.ListOptions{PerPage: 30})
	if err != nil {
		if resp == nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil, nil
		}
		if resp.StatusCode == http.StatusUnauthorized {
			// token 无效或过期：给出可读原因。
			return nil, fmt.Errorf("%s", i18n.T("log.updater_github_unauthorized"))
		}
		return nil, fmt.Errorf("%s", i18n.T("log.updater_github_api_error", "Status", resp.StatusCode, "Body", err.Error()))
	}
	slog.Info(i18n.T("log.updater_release_list",
		"Count", len(list), "Current", req.CurrentVersion, "Items", githubReleaseSummary(list)))
	includePrerelease := m.preReleaseEnabled()
	var candidates []*githubsdk.RepositoryRelease
	for _, r := range list {
		if r == nil || r.GetDraft() {
			continue
		}
		if !includePrerelease && r.GetPrerelease() {
			continue
		}
		// 仅当候选版本高于当前版本时才进入候选并触发 compare 校验。
		if !isNewerVersion(r.GetTagName(), req.CurrentVersion) {
			continue
		}
		candidates = append(candidates, r)
	}
	slog.Info(i18n.T("log.updater_release_filtered",
		"Count", len(candidates), "Current", req.CurrentVersion, "Items", githubReleaseSummary(candidates)))
	// 按 semver 从高到低校验分支归属，命中第一个属于 main 的版本即停止，
	// 避免对每个候选都发起 compare 请求（同一提交结果在 cache 内复用）。
	slices.SortStableFunc(candidates, func(a, b *githubsdk.RepositoryRelease) int {
		return semver.Compare(canonicalSemver(b.GetTagName()), canonicalSemver(a.GetTagName()))
	})
	cache := make(map[string]bool)
	var rel *githubsdk.RepositoryRelease
	for _, r := range candidates {
		ok, err := m.commitOnUpdaterBranch(ctx, sourceGitHub, r.GetTargetCommitish(), cache)
		if err != nil {
			return nil, err
		}
		if ok {
			rel = r
			break
		}
	}
	if rel == nil {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	slog.Info(i18n.T("log.updater_release_picked", "Tag", rel.GetTagName()))
	out, err := m.buildRelease(ctx, req, rel.GetTagName(), rel.GetName(), rel.GetBody(), rel.GetHTMLURL(), rel.GetDraft(), githubPublishedAt(rel), githubAssets(rel.Assets), nil, nil)
	if err != nil || out == nil {
		return out, err
	}
	out.Channel = releaseChannel(rel.GetPrerelease())
	return out, nil
}

func (m *mirrorProvider) checkStableCNB(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	client, err := m.newCNBClient()
	if err != nil {
		return nil, err
	}
	list, resp, err := client.Releases.ListReleases(ctx, cnbRepoSlug, &cnb.ListReleasesOptions{Page: 1, PageSize: 20})
	if err != nil {
		if resp == nil {
			return nil, err
		}
		switch resp.StatusCode {
		case http.StatusNotFound:
			return nil, nil
		case http.StatusUnauthorized:
			// 401 基本都是构建期注入的 CNB Token 无效或已过期（如误用了流水线临时令牌），
			// 单独给出可读原因，不把 SDK 原始错误（含 URL / traceid）直接丢给用户。
			return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_unauthorized"))
		}
		return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_api_error", "Status", resp.StatusCode, "Body", err.Error()))
	}
	slog.Info(i18n.T("log.updater_release_list",
		"Count", len(list), "Current", req.CurrentVersion, "Items", cnbReleaseSummary(list)))
	// 预发布开关打开时 rc/beta/nightly 等 semver 预发布也参与候选。
	candidates := cnbReleaseCandidates(list, req.CurrentVersion, m.preReleaseEnabled())
	slog.Info(i18n.T("log.updater_release_filtered",
		"Count", len(candidates), "Current", req.CurrentVersion, "Items", cnbReleaseSummary(candidates)))
	if len(candidates) == 0 {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	// 按 semver 从高到低校验分支归属（tag_commitish 始终是 SHA，需经 compare 接口判断）。
	cache := make(map[string]bool)
	var picked *cnbapi.Release
	for _, c := range candidates {
		ok, err := m.commitOnUpdaterBranch(ctx, sourceCNB, c.TagCommitish, cache)
		if err != nil {
			return nil, err
		}
		if ok {
			picked = c
			break
		}
	}
	if picked == nil {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	slog.Info(i18n.T("log.updater_release_picked", "Tag", picked.TagName))
	// 列表不含 assets/hash，按 tag 拉详情。
	rel, detailResp, err := client.Releases.GetReleaseByTag(ctx, cnbRepoSlug, picked.TagName)
	if err != nil {
		if detailResp == nil {
			return nil, err
		}
		switch detailResp.StatusCode {
		case http.StatusNotFound:
			return nil, nil
		case http.StatusUnauthorized:
			return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_unauthorized"))
		}
		return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_api_error", "Status", detailResp.StatusCode, "Body", err.Error()))
	}
	if rel == nil {
		return nil, nil
	}
	// 详情版本也必须高于当前版本，不高于当前版本时直接结束，不请求 compare。
	if !isNewerVersion(rel.TagName, req.CurrentVersion) {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	// 详情兜底：列表阶段已按分支过滤，这里再确认一次，防止列表元数据缺失/不一致。
	ok, err := m.commitOnUpdaterBranch(ctx, sourceCNB, rel.TagCommitish, cache)
	if err != nil {
		return nil, err
	}
	if !ok {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	return m.releaseFromCNB(ctx, req, rel, rel.Prerelease)
}

func (m *mirrorProvider) checkStableGitLab(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	client, err := m.newGitLabClient()
	if err != nil {
		return nil, err
	}
	list, resp, err := client.Releases.ListReleases(gitlabRepoSlug, &gitlab.ListReleasesOptions{
		ListOptions: gitlab.ListOptions{Page: 1, PerPage: 20},
	})
	if err != nil {
		if resp == nil {
			return nil, err
		}
		switch resp.StatusCode {
		case http.StatusNotFound:
			return nil, nil
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("%s", i18n.T("log.updater_gitlab_unauthorized"))
		}
		return nil, fmt.Errorf("%s", i18n.T("log.updater_gitlab_api_error", "Status", resp.StatusCode, "Body", err.Error()))
	}
	slog.Info(i18n.T("log.updater_release_list",
		"Count", len(list), "Current", req.CurrentVersion, "Items", gitlabReleaseSummary(list)))
	candidates := gitlabReleaseCandidates(list, req.CurrentVersion, m.preReleaseEnabled())
	slog.Info(i18n.T("log.updater_release_filtered",
		"Count", len(candidates), "Current", req.CurrentVersion, "Items", gitlabReleaseSummary(candidates)))
	if len(candidates) == 0 {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	cache := make(map[string]bool)
	var picked *gitlab.Release
	for _, c := range candidates {
		ok, err := m.commitOnUpdaterBranch(ctx, sourceGitLab, c.TagName, cache)
		if err != nil {
			return nil, err
		}
		if ok {
			picked = c
			break
		}
	}
	if picked == nil {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	slog.Info(i18n.T("log.updater_release_picked", "Tag", picked.TagName))
	assets, checksumURL := gitlabReleaseAssets(picked)
	extraMeta := map[string]any{}
	if checksumURL != "" {
		extraMeta["gitlab.checksum.url"] = checksumURL
	}
	out, err := m.buildRelease(ctx, req, picked.TagName, picked.Name, picked.Description,
		m.gitlabReleaseURL(picked), picked.UpcomingRelease, gitlabReleasedAt(picked), assets, nil, extraMeta)
	if err != nil || out == nil {
		return out, err
	}
	out.Channel = releaseChannel(isPrereleaseTag(picked.TagName))
	return out, nil
}

func (m *mirrorProvider) checkStableGitee(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	client := m.newGiteeClient()
	owner, name := m.giteeOwnerRepo()
	page, perPage := int32(1), int32(20)
	params := giteerepositories.NewGetReleasesParamsWithContext(ctx)
	params.SetOwner(owner)
	params.SetRepo(name)
	params.SetPage(&page)
	params.SetPerPage(&perPage)
	params.SetHTTPClient(m.checkClient)
	params.SetAccessToken(m.giteeAccessToken())
	listResp, err := client.Repositories.GetReleases(params)
	if err != nil {
		switch code := giteeadapter.GetErrorCode(err); code {
		case http.StatusNotFound:
			return nil, nil
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("%s", i18n.T("log.updater_gitee_unauthorized"))
		case 0:
			return nil, err
		default:
			return nil, fmt.Errorf("%s", i18n.T("log.updater_gitee_api_error", "Status", code, "Body", err.Error()))
		}
	}
	if listResp == nil {
		return nil, nil
	}
	list := listResp.Payload
	slog.Info(i18n.T("log.updater_release_list",
		"Count", len(list), "Current", req.CurrentVersion, "Items", giteeReleaseSummary(list)))
	candidates := giteeReleaseCandidates(list, req.CurrentVersion, m.preReleaseEnabled())
	slog.Info(i18n.T("log.updater_release_filtered",
		"Count", len(candidates), "Current", req.CurrentVersion, "Items", giteeReleaseSummary(candidates)))
	if len(candidates) == 0 {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	cache := make(map[string]bool)
	var picked *giteemodels.Release
	for _, c := range candidates {
		ok, err := m.commitOnUpdaterBranch(ctx, sourceGitee, c.TagName, cache)
		if err != nil {
			return nil, err
		}
		if ok {
			picked = c
			break
		}
	}
	if picked == nil {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	slog.Info(i18n.T("log.updater_release_picked", "Tag", picked.TagName))
	assets, checksumURL, err := m.giteeReleaseAssets(ctx, client, picked)
	if err != nil {
		return nil, err
	}
	extraMeta := map[string]any{}
	if checksumURL != "" {
		extraMeta["gitee.checksum.url"] = checksumURL
	}
	out, err := m.buildRelease(ctx, req, picked.TagName, picked.Name, picked.Body,
		m.giteeReleaseURL(picked), false, giteeReleasedAt(picked), assets, nil, extraMeta)
	if err != nil || out == nil {
		return out, err
	}
	out.Channel = releaseChannel(picked.Prerelease || isPrereleaseTag(picked.TagName))
	return out, nil
}

func (m *mirrorProvider) newGiteeClient() *giteeclient.Gitee {
	return giteeclient.NewHTTPClient(nil)
}

func (m *mirrorProvider) giteeOwnerRepo() (string, string) {
	slug := strings.TrimSpace(m.repo)
	if slug == "" {
		slug = giteeRepoSlug
	}
	owner, name, ok := strings.Cut(slug, "/")
	if !ok || owner == "" || name == "" {
		owner, name, _ = strings.Cut(giteeRepoSlug, "/")
	}
	return owner, name
}

func (m *mirrorProvider) giteeAccessToken() *string {
	if m.giteeToken == "" {
		return nil
	}
	token := m.giteeToken
	return &token
}

func (m *mirrorProvider) giteeReleaseAssets(ctx context.Context, client *giteeclient.Gitee, rel *giteemodels.Release) ([]github.ReleaseAsset, string, error) {
	if rel == nil || rel.ID == 0 {
		return nil, "", nil
	}
	owner, name := m.giteeOwnerRepo()
	page, perPage := int32(1), int32(100)
	params := giteerepositories.NewGetReleasesReleaseIDAttachFilesParamsWithContext(ctx)
	params.SetOwner(owner)
	params.SetRepo(name)
	params.SetReleaseID(rel.ID)
	params.SetPage(&page)
	params.SetPerPage(&perPage)
	params.SetHTTPClient(m.checkClient)
	params.SetAccessToken(m.giteeAccessToken())
	resp, err := client.Repositories.GetReleasesReleaseIDAttachFiles(params)
	if err != nil {
		switch code := giteeadapter.GetErrorCode(err); code {
		case http.StatusNotFound:
			return nil, "", nil
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, "", fmt.Errorf("%s", i18n.T("log.updater_gitee_unauthorized"))
		case 0:
			return nil, "", err
		default:
			return nil, "", fmt.Errorf("%s", i18n.T("log.updater_gitee_api_error", "Status", code, "Body", err.Error()))
		}
	}
	if resp == nil {
		return nil, "", nil
	}
	assets := make([]github.ReleaseAsset, 0, len(resp.Payload))
	checksumURL := ""
	for _, f := range resp.Payload {
		if f == nil || f.Name == "" || f.BrowserDownloadURL == "" {
			continue
		}
		if f.Name == checksumAsset {
			checksumURL = f.BrowserDownloadURL
		}
		assets = append(assets, github.ReleaseAsset{
			Name: f.Name,
			Size: int64(f.Size),
			URL:  f.BrowserDownloadURL,
		})
	}
	return assets, checksumURL, nil
}

func (m *mirrorProvider) giteeReleaseURL(rel *giteemodels.Release) string {
	if rel == nil || rel.TagName == "" {
		return ""
	}
	repo := strings.TrimSpace(m.repo)
	if repo == "" {
		repo = giteeRepoSlug
	}
	return fmt.Sprintf("https://gitee.com/%s/releases/tag/%s", repo, rel.TagName)
}

func giteeReleasedAt(rel *giteemodels.Release) time.Time {
	if rel == nil {
		return time.Time{}
	}
	return time.Time(rel.CreatedAt)
}

func giteeReleaseCandidates(rels []*giteemodels.Release, currentVersion string, includePrerelease bool) []*giteemodels.Release {
	var out []*giteemodels.Release
	for _, rel := range rels {
		if rel == nil {
			continue
		}
		tag := canonicalSemver(rel.TagName)
		if !semver.IsValid(tag) {
			continue
		}
		if !includePrerelease && (rel.Prerelease || isPrereleaseTag(rel.TagName)) {
			continue
		}
		if !isNewerVersion(rel.TagName, currentVersion) {
			continue
		}
		out = append(out, rel)
	}
	slices.SortStableFunc(out, func(a, b *giteemodels.Release) int {
		return semver.Compare(canonicalSemver(b.TagName), canonicalSemver(a.TagName))
	})
	return out
}

func giteeReleaseSummary(list []*giteemodels.Release) string {
	if len(list) == 0 {
		return "-"
	}
	items := make([]string, 0, len(list))
	for _, r := range list {
		if r == nil {
			items = append(items, "<nil>")
			continue
		}
		items = append(items, fmt.Sprintf("%s(pre=%t,id=%d,commit=%s)",
			r.TagName, r.Prerelease, r.ID, r.TargetCommitish))
	}
	return strings.Join(items, ", ")
}

func (m *mirrorProvider) gitlabBase() string {
	base := strings.TrimSpace(m.gitlabBaseURL)
	if base == "" {
		base = gitlabAPIBase
	}
	return strings.TrimRight(base, "/") + "/"
}

func (m *mirrorProvider) newGitLabClient() (*gitlab.Client, error) {
	return gitlab.NewClient(
		m.gitlabToken,
		gitlab.WithHTTPClient(m.checkClient),
		gitlab.WithBaseURL(m.gitlabBase()),
	)
}

func gitlabReleaseAssets(rel *gitlab.Release) ([]github.ReleaseAsset, string) {
	if rel == nil {
		return nil, ""
	}
	links := rel.Assets.Links
	assets := make([]github.ReleaseAsset, 0, len(links))
	checksumURL := ""
	for _, link := range links {
		if link == nil {
			continue
		}
		name := gitlabLinkName(link)
		u := link.DirectAssetURL
		if u == "" {
			u = link.URL
		}
		if name == checksumAsset {
			checksumURL = u
		}
		assets = append(assets, github.ReleaseAsset{
			Name: name,
			URL:  u,
		})
	}
	return assets, checksumURL
}

func gitlabLinkName(link *gitlab.ReleaseLink) string {
	if link == nil {
		return ""
	}
	if link.Name != "" {
		return link.Name
	}
	u := link.DirectAssetURL
	if u == "" {
		u = link.URL
	}
	if i := strings.LastIndex(u, "/"); i >= 0 && i+1 < len(u) {
		return u[i+1:]
	}
	return u
}

func (m *mirrorProvider) gitlabReleaseURL(rel *gitlab.Release) string {
	if rel == nil {
		return ""
	}
	if rel.Links.Self != "" {
		return rel.Links.Self
	}
	if rel.TagName == "" {
		return ""
	}
	repo := m.repo
	if repo == "" {
		repo = gitlabRepoSlug
	}
	return fmt.Sprintf("%s%s/-/releases/%s", m.gitlabBase(), repo, rel.TagName)
}

func gitlabReleasedAt(rel *gitlab.Release) time.Time {
	if rel == nil {
		return time.Time{}
	}
	if rel.ReleasedAt != nil {
		return *rel.ReleasedAt
	}
	if rel.CreatedAt != nil {
		return *rel.CreatedAt
	}
	return time.Time{}
}

func isPrereleaseTag(tag string) bool {
	return semver.Prerelease(canonicalSemver(tag)) != ""
}

func gitlabReleaseCandidates(rels []*gitlab.Release, currentVersion string, includePrerelease bool) []*gitlab.Release {
	var out []*gitlab.Release
	for _, rel := range rels {
		if rel == nil {
			continue
		}
		tag := canonicalSemver(rel.TagName)
		if rel.UpcomingRelease || !semver.IsValid(tag) {
			continue
		}
		if !includePrerelease && isPrereleaseTag(rel.TagName) {
			continue
		}
		if !isNewerVersion(rel.TagName, currentVersion) {
			continue
		}
		out = append(out, rel)
	}
	slices.SortStableFunc(out, func(a, b *gitlab.Release) int {
		return semver.Compare(canonicalSemver(b.TagName), canonicalSemver(a.TagName))
	})
	return out
}

func gitlabReleaseSummary(list []*gitlab.Release) string {
	if len(list) == 0 {
		return "-"
	}
	items := make([]string, 0, len(list))
	for _, r := range list {
		if r == nil {
			items = append(items, "<nil>")
			continue
		}
		items = append(items, fmt.Sprintf("%s(upcoming=%t,pre=%t,commit=%s)",
			r.TagName, r.UpcomingRelease, isPrereleaseTag(r.TagName), r.Commit.ID))
	}
	return strings.Join(items, ", ")
}

// newCNBClient 基于检测客户端构建 CNB SDK 客户端（复用全局 transport 与鉴权）。
func (m *mirrorProvider) newCNBClient() (*cnb.Client, error) {
	client := cnb.NewClient(m.checkClient)
	if token := strings.TrimSpace(m.cnbToken); token != "" {
		client = client.WithAuthToken(token)
	}
	return client.WithURLs(cnbAPIBase)
}

// newGitHubClient 基于检测客户端构建 GitHub SDK 客户端（复用全局 transport 与鉴权）。
func (m *mirrorProvider) newGitHubClient() (*githubsdk.Client, error) {
	base := strings.TrimRight(m.baseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	opts := []githubsdk.ClientOptionsFunc{
		githubsdk.WithHTTPClient(m.checkClient),
		githubsdk.WithURLs(&base, nil),
	}
	if m.githubToken != "" {
		opts = append(opts, githubsdk.WithAuthToken(m.githubToken))
	}
	return githubsdk.NewClient(opts...)
}

// parseCNBTime 解析 CNB 接口返回的 RFC3339 时间串，失败返回零值。
func parseCNBTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

// cnbAssets 将 CNB 资产列表转为平台匹配用资产与平行的 sha256 摘要列表。
func cnbAssets(in []*cnbapi.ReleaseAsset) ([]github.ReleaseAsset, []string) {
	assets := make([]github.ReleaseAsset, len(in))
	hashes := make([]string, len(in))
	for i, a := range in {
		if a == nil {
			continue
		}
		assets[i] = github.ReleaseAsset{
			Name:        a.Name,
			ContentType: a.ContentType,
			Size:        int64(a.Size),
			URL:         a.BrowserDownloadUrl,
		}
		hashes[i] = a.HashValue
	}
	return assets, hashes
}

func (m *mirrorProvider) releaseFromCNB(ctx context.Context, req wailsupdater.CheckRequest, rel *cnbapi.Release, prerelease bool) (*wailsupdater.Release, error) {
	if rel == nil || rel.Draft {
		return nil, nil
	}
	// 版本新旧由 cnbReleaseCandidates 按 semver 判定，这里不再重复比较。
	assets, hashes := cnbAssets(rel.Assets)
	out, err := m.buildRelease(ctx, req, rel.TagName, rel.Name, rel.Body, "", rel.Draft, parseCNBTime(rel.PublishedAt), assets, hashes, nil)
	if err != nil || out == nil {
		return out, err
	}
	out.Version = strings.TrimPrefix(rel.TagName, "v")
	out.Channel = releaseChannel(prerelease)
	return out, nil
}

// githubReleaseSummary 拼出版本列表日志用的摘要，格式：
// tag(draft=...,pre=...,commitish=...)，空列表返回 "-"。
func githubReleaseSummary(list []*githubsdk.RepositoryRelease) string {
	if len(list) == 0 {
		return "-"
	}
	items := make([]string, 0, len(list))
	for _, r := range list {
		if r == nil {
			items = append(items, "<nil>")
			continue
		}
		items = append(items, fmt.Sprintf("%s(draft=%t,pre=%t,commitish=%s)",
			r.GetTagName(), r.GetDraft(), r.GetPrerelease(), r.GetTargetCommitish()))
	}
	return strings.Join(items, ", ")
}

// cnbReleaseSummary 拼出 CNB 版本列表日志用的摘要，格式同 githubReleaseSummary。
func cnbReleaseSummary(list []*cnbapi.Release) string {
	if len(list) == 0 {
		return "-"
	}
	items := make([]string, 0, len(list))
	for _, r := range list {
		if r == nil {
			items = append(items, "<nil>")
			continue
		}
		items = append(items, fmt.Sprintf("%s(draft=%t,pre=%t,commitish=%s)",
			r.TagName, r.Draft, r.Prerelease, r.TagCommitish))
	}
	return strings.Join(items, ", ")
}

// isNewerVersion 判断候选 tag 是否为合法 semver 且版本高于 currentVersion。
// 用于候选筛选：只有更高的候选才会触发 compare 分支归属校验。
func isNewerVersion(candidate, currentVersion string) bool {
	tag := canonicalSemver(candidate)
	return semver.IsValid(tag) && semver.Compare(tag, canonicalSemver(currentVersion)) > 0
}

// canonicalSemver 统一成 semver 包要求的 v 前缀形式（v1.2.3-rc.1）。
func canonicalSemver(version string) string {
	return "v" + strings.TrimPrefix(strings.TrimPrefix(version, "v"), "V")
}

// releaseChannel 按是否预发布返回渠道标识。
func releaseChannel(prerelease bool) string {
	if prerelease {
		return "prerelease"
	}
	return "stable"
}

// cnbReleaseCandidates 返回 CNB Release 列表中非草稿、semver 合法且高于当前版本的候选，
// includePrerelease 为 false 时排除预发布；rc/beta/nightly 等合法 semver 预发布参与候选。
// 结果按 semver 从高到低排序，分支归属由调用方经 compare 接口逐个校验。
func cnbReleaseCandidates(rels []*cnbapi.Release, currentVersion string, includePrerelease bool) []*cnbapi.Release {
	var out []*cnbapi.Release
	for _, rel := range rels {
		if rel == nil {
			continue
		}
		tag := canonicalSemver(rel.TagName)
		if rel.Draft || (!includePrerelease && rel.Prerelease) || !semver.IsValid(tag) {
			continue
		}
		// 仅当候选版本高于当前版本时才进入候选并触发 compare 校验。
		if !isNewerVersion(rel.TagName, currentVersion) {
			continue
		}
		out = append(out, rel)
	}
	slices.SortStableFunc(out, func(a, b *cnbapi.Release) int {
		return semver.Compare(canonicalSemver(b.TagName), canonicalSemver(a.TagName))
	})
	return out
}

// isUpdaterBranchName 判断 commitish 是否直接指向更新分支（如 "main" / "refs/heads/main"）。
func isUpdaterBranchName(commitish string) bool {
	commitish = strings.TrimSpace(commitish)
	commitish = strings.TrimPrefix(commitish, "refs/heads/")
	return commitish == updaterBranch
}

// isCommitSHA 判断 commitish 是否为合法 git 提交 SHA（7~40 位十六进制）。
func isCommitSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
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

// sameCommit 判断两个提交标识是否指向同一提交（容忍短 SHA 前缀与大小写差异）。
func sameCommit(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if len(a) < len(b) {
		return strings.HasPrefix(b, a)
	}
	return strings.HasPrefix(a, b)
}

// commitOnUpdaterBranch 判断 commitish 指向的提交是否属于 updaterBranch。
// 分支名直接比对；SHA 通过 compare 接口校验是否属于该分支，不能直接比较字段值
// （GitHub target_commitish 可能是分支名也可能是提交 SHA，CNB tag_commitish 始终是 SHA）。
// cache 在同一次检测内复用 compare 结果，避免对同一提交重复请求。
func (m *mirrorProvider) commitOnUpdaterBranch(ctx context.Context, source, commitish string, cache map[string]bool) (bool, error) {
	commitish = strings.TrimSpace(commitish)
	if commitish == "" {
		return false, nil
	}
	if isUpdaterBranchName(commitish) {
		return true, nil
	}
	if source != sourceGitLab && source != sourceGitee && !isCommitSHA(commitish) {
		// 其他分支名（dev / feature/x 等）一律不参与候选。
		return false, nil
	}
	if ok, hit := cache[commitish]; hit {
		return ok, nil
	}
	var (
		ok  bool
		err error
	)
	if source == sourceCNB {
		ok, err = m.cnbCommitOnUpdaterBranch(ctx, commitish)
	} else if source == sourceGitLab {
		ok, err = m.gitlabCommitOnUpdaterBranch(ctx, commitish)
	} else if source == sourceGitee {
		ok, err = m.giteeCommitOnUpdaterBranch(ctx, commitish)
	} else {
		ok, err = m.githubCommitOnUpdaterBranch(ctx, commitish)
	}
	if err != nil {
		return false, err
	}
	cache[commitish] = ok
	return ok, nil
}

// githubCommitOnUpdaterBranch 通过 GitHub compare 接口校验提交是否属于 main 分支。
// 以提交为 base、main 为 head 比较：commitish 是 main 的祖先时 status 为 ahead/identical。
func (m *mirrorProvider) githubCommitOnUpdaterBranch(ctx context.Context, commitish string) (bool, error) {
	client, err := m.newGitHubClient()
	if err != nil {
		return false, err
	}
	owner, name, _ := strings.Cut(m.repo, "/")
	comp, resp, err := client.Repositories.CompareCommits(ctx, owner, name, commitish, updaterBranch, nil)
	if err != nil {
		if resp == nil {
			return false, err
		}
		switch resp.StatusCode {
		case http.StatusNotFound:
			return false, nil
		case http.StatusUnauthorized:
			return false, fmt.Errorf("%s", i18n.T("log.updater_github_unauthorized"))
		}
		return false, fmt.Errorf("%s", i18n.T("log.updater_github_api_error", "Status", resp.StatusCode, "Body", err.Error()))
	}
	switch comp.GetStatus() {
	case "ahead", "identical":
		return true, nil
	case "behind", "diverged":
		return false, nil
	}
	// 个别代理/兼容实现可能不返回 status，兜底用 merge_base_commit 判断。
	return comp.GetMergeBaseCommit() != nil && sameCommit(commitish, comp.GetMergeBaseCommit().GetSHA()), nil
}

// cnbCommitOnUpdaterBranch 通过 CNB compare 接口校验提交是否属于 main 分支。
// 以提交为 base、main 为 head 比较：commitish 是 main 的祖先时 merge_base_commit 即该提交。
func (m *mirrorProvider) cnbCommitOnUpdaterBranch(ctx context.Context, commitish string) (bool, error) {
	client, err := m.newCNBClient()
	if err != nil {
		return false, err
	}
	comp, resp, err := client.Git.GetCompareCommits(ctx, cnbRepoSlug, commitish+"..."+updaterBranch)
	if err != nil {
		if resp == nil {
			return false, err
		}
		switch resp.StatusCode {
		case http.StatusNotFound:
			return false, nil
		case http.StatusUnauthorized:
			return false, fmt.Errorf("%s", i18n.T("log.updater_cnb_unauthorized"))
		}
		return false, fmt.Errorf("%s", i18n.T("log.updater_cnb_api_error", "Status", resp.StatusCode, "Body", err.Error()))
	}
	if comp == nil || comp.MergeBaseCommit == nil {
		return false, nil
	}
	return sameCommit(commitish, comp.MergeBaseCommit.Sha), nil
}

// gitlabCommitOnUpdaterBranch 通过 GitLab compare 接口校验 tag 是否属于 main 分支。
// from=main、to=tag：tag 是 main 的祖先（或同一提交）时，tag 独有的提交列表为空。
func (m *mirrorProvider) gitlabCommitOnUpdaterBranch(ctx context.Context, ref string) (bool, error) {
	client, err := m.newGitLabClient()
	if err != nil {
		return false, err
	}
	from, to := updaterBranch, ref
	comp, resp, err := client.Repositories.Compare(gitlabRepoSlug, &gitlab.CompareOptions{From: &from, To: &to})
	if err != nil {
		if resp == nil {
			return false, err
		}
		switch resp.StatusCode {
		case http.StatusNotFound:
			return false, nil
		case http.StatusUnauthorized, http.StatusForbidden:
			return false, fmt.Errorf("%s", i18n.T("log.updater_gitlab_unauthorized"))
		}
		return false, fmt.Errorf("%s", i18n.T("log.updater_gitlab_api_error", "Status", resp.StatusCode, "Body", err.Error()))
	}
	if comp == nil {
		return false, nil
	}
	if comp.CompareSameRef {
		return true, nil
	}
	return len(comp.Commits) == 0, nil
}

// giteeCommitOnUpdaterBranch 通过 Gitee compare 接口校验 tag 是否属于 main 分支。
// base=main、head=tag：tag 是 main 的祖先（或同一提交）时，tag 独有的提交列表为空。
func (m *mirrorProvider) giteeCommitOnUpdaterBranch(ctx context.Context, ref string) (bool, error) {
	client := m.newGiteeClient()
	owner, name := m.giteeOwnerRepo()
	params := giteerepositories.NewGetCompareBaseHeadParamsWithContext(ctx)
	params.SetOwner(owner)
	params.SetRepo(name)
	params.SetBase(updaterBranch)
	params.SetHead(ref)
	params.SetHTTPClient(m.checkClient)
	params.SetAccessToken(m.giteeAccessToken())
	resp, err := client.Repositories.GetCompareBaseHead(params)
	if err != nil {
		switch code := giteeadapter.GetErrorCode(err); code {
		case http.StatusNotFound:
			return false, nil
		case http.StatusUnauthorized, http.StatusForbidden:
			return false, fmt.Errorf("%s", i18n.T("log.updater_gitee_unauthorized"))
		case 0:
			return false, err
		default:
			return false, fmt.Errorf("%s", i18n.T("log.updater_gitee_api_error", "Status", code, "Body", err.Error()))
		}
	}
	if resp == nil || resp.Payload == nil {
		return false, nil
	}
	return len(resp.Payload.Commits) == 0, nil
}

// githubPublishedAt 返回 GitHub Release 的发布时间，缺失时为零值。
func githubPublishedAt(r *githubsdk.RepositoryRelease) time.Time {
	if r == nil || r.PublishedAt == nil {
		return time.Time{}
	}
	return r.PublishedAt.Time
}

// githubAssets 将 GitHub SDK 资产列表转为平台匹配用资产。
func githubAssets(in []*githubsdk.ReleaseAsset) []github.ReleaseAsset {
	assets := make([]github.ReleaseAsset, len(in))
	for i, a := range in {
		if a == nil {
			continue
		}
		assets[i] = github.ReleaseAsset{
			Name:        a.GetName(),
			ContentType: a.GetContentType(),
			Size:        int64(a.GetSize()),
			URL:         a.GetBrowserDownloadURL(),
		}
	}
	return assets
}

// buildRelease 将 Release 元数据组装为 wailsupdater.Release，挑选匹配当前平台的资产。
// assetHashes 与 assets 平行（按索引对应），为各资产自带的 sha256 摘要
// （CNB 提供；GitHub 路径传 nil），非空时优先用于校验，避免依赖 SHA256SUMS 侧车文件。
func (m *mirrorProvider) buildRelease(ctx context.Context, req wailsupdater.CheckRequest, tag, name, body, htmlURL string, draft bool, publishedAt time.Time, assets []github.ReleaseAsset, assetHashes []string, extraMetadata map[string]any) (*wailsupdater.Release, error) {
	if draft {
		return nil, nil
	}
	idx := m.assetMatcher(req, assets)
	if idx < 0 || idx >= len(assets) {
		return nil, fmt.Errorf("%s", i18n.T("log.updater_no_asset", "Tag", tag, "Platform", req.Platform, "Arch", req.Arch))
	}
	picked := assets[idx]

	out := &wailsupdater.Release{
		// 版本号取 tag 去掉 v 前缀（如 0.2.9-nightly.20261214），窗口展示时再拼 v。
		Version:     strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V"),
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
	for k, v := range extraMetadata {
		out.Metadata[k] = v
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
	if digest, ok := m.fetchChecksumViaMirror(ctx, out, "SHA256SUMS"); ok {
		out.Verification = &wailsupdater.Verification{DigestAlgo: "sha256", Digest: digest}
	} else if out.Verification == nil {
		slog.Warn(i18n.T("log.updater_checksum_fetch_failed"))
	}
	return out, nil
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
	// 【临时】开发版本照常下载并校验一致性，但不安装：框架没有「校验后、安装前」的钩子，
	// 所以把写入 dst 的数据同步算一份 sha256，下载完成后自行与发布方摘要比对（见 devNoInstallError）。
	var devDigest hash.Hash
	if m.devNoInstall {
		devDigest = sha256.New()
		dst = io.MultiWriter(dst, devDigest)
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
		// 优先用发布页直链：Wails 官方 github provider 写进 metadata 的 github.asset.url 是
		// API 资产地址（api.github.com/.../releases/assets/<id>），它不能走 dl-stats 中转
		// （代理只接受 github.com 直链，会返回 400），匿名下载还受 60 次/小时限流；
		// 按 tag + 文件名拼出的直链可匿名下载，且能被中转正常计数。
		ghURL := ""
		if tag != "" && m.repo != "" {
			ghURL = fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", m.repo, tag, file)
		}
		if ghURL == "" {
			ghURL, _ = rel.Metadata["github.asset.url"].(string)
		}
		if !isGitHubURL(ghURL) {
			return fmt.Errorf("%s", i18n.T("log.updater_release_missing_metadata"))
		}
		candidates = append(candidates,
			candidate{"dl-stats(github)", dlStatsProxy + ghURL},
			candidate{"github", ghURL},
		)
	} else if m.selectedSource() == sourceGitLab {
		glURL, _ := rel.Metadata["github.asset.url"].(string)
		if glURL == "" && tag != "" && file != "" {
			repo := m.repo
			if repo == "" {
				repo = gitlabRepoSlug
			}
			glURL = fmt.Sprintf("%s%s/-/releases/%s/downloads/%s", m.gitlabBase(), repo, tag, file)
		}
		parsed, err := url.Parse(glURL)
		if glURL == "" || err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
			return fmt.Errorf("%s", i18n.T("log.updater_release_missing_metadata"))
		}
		candidates = append(candidates,
			candidate{"dl-stats(gitlab)", dlStatsProxy + glURL},
		)
	} else if m.selectedSource() == sourceGitee {
		gtURL, _ := rel.Metadata["github.asset.url"].(string)
		if gtURL == "" && tag != "" && file != "" {
			repo := m.repo
			if repo == "" {
				repo = giteeRepoSlug
			}
			gtURL = fmt.Sprintf("https://gitee.com/%s/releases/download/%s/%s", repo, tag, file)
		}
		parsed, err := url.Parse(gtURL)
		if gtURL == "" || err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
			return fmt.Errorf("%s", i18n.T("log.updater_release_missing_metadata"))
		}
		candidates = append(candidates,
			candidate{"dl-stats(gitee)", dlStatsProxy + gtURL},
		)
	} else {
		if u := m.buildURL(cnbDownloadTpl, tag, file); u != "" {
			candidates = append(candidates,
				candidate{"dl-stats(cnb)", dlStatsProxy + u},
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
		if devDigest != nil {
			return devNoInstallError(rel, devDigest.Sum(nil))
		}
		return nil
	}
	// 所有下载源均失败。
	return fmt.Errorf("%s", i18n.T("log.updater_download_all_failed"))
}

// devNoInstallError 【临时】开发版本下载完成后的收尾：比对 sha256，并把结果包装成错误返回。
// 无论校验通过与否都返回错误，使 updater 框架停在错误态并丢弃暂存文件，不进入安装与重启。
func devNoInstallError(rel *wailsupdater.Release, got []byte) error {
	file := rel.Artifact.Filename
	if rel.Verification == nil || !strings.EqualFold(rel.Verification.DigestAlgo, "sha256") {
		msg := i18n.T("log.updater_dev_verify_missing", "Version", buildinfo.Version, "File", file)
		slog.Warn(msg)
		return errors.New(msg)
	}
	want := rel.Verification.Digest
	if !bytes.Equal(got, want) {
		msg := i18n.T("log.updater_dev_verify_mismatch",
			"Version", buildinfo.Version, "File", file,
			"Expected", hex.EncodeToString(want), "Actual", hex.EncodeToString(got))
		slog.Warn(msg)
		return errors.New(msg)
	}
	msg := i18n.T("log.updater_dev_verified",
		"Version", buildinfo.Version, "File", file, "Size", rel.Artifact.Size)
	slog.Info(msg)
	return errors.New(msg)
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

// fetchChecksumViaMirror 按页面配置的单一源拉取校验侧车文件（如 SHA256SUMS），
// 解析出目标资产（rel.Artifact.Filename）的 sha256 摘要。
// 返回 (摘要, 是否成功)。
func (m *mirrorProvider) fetchChecksumViaMirror(ctx context.Context, rel *wailsupdater.Release, sidecar string) ([]byte, bool) {
	// 兜底：rel 缺失不应 panic（否则会拖垮主进程）。
	// 注意：不能因 rel.Metadata == nil 直接失败——out 是手工构造的。
	// 这里统一用 Metadata["github.release.tag"]，取不到时再回退 rel.Version（稳定版 tag 即发布版本号）。
	if rel == nil {
		slog.Warn(i18n.T("log.updater_checksum_fetch_failed"))
		return nil, false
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
	} else if m.selectedSource() == sourceGitLab {
		if u, _ := rel.Metadata["gitlab.checksum.url"].(string); u != "" {
			urls = append(urls, u)
		}
		if tag != "" {
			repo := m.repo
			if repo == "" {
				repo = gitlabRepoSlug
			}
			urls = append(urls, fmt.Sprintf("%s%s/-/releases/%s/downloads/%s", m.gitlabBase(), repo, tag, sidecar))
		}
	} else if m.selectedSource() == sourceGitee {
		if u, _ := rel.Metadata["gitee.checksum.url"].(string); u != "" {
			urls = append(urls, u)
		}
		if tag != "" {
			repo := m.repo
			if repo == "" {
				repo = giteeRepoSlug
			}
			urls = append(urls, fmt.Sprintf("https://gitee.com/%s/releases/download/%s/%s", repo, tag, sidecar))
		}
	} else {
		if tag != "" {
			if u := m.buildURL(cnbDownloadTpl, tag, sidecar); u != "" {
				urls = append(urls, u)
			}
		}
	}
	if len(urls) == 0 {
		// 既无 tag 也无资产 URL，无法拼出任何地址，明确记录原因而非静默失败。
		slog.Warn(i18n.T("log.updater_checksum_no_url", "Tag", tag))
		return nil, false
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
		return digest, true
	}
	return nil, false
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
