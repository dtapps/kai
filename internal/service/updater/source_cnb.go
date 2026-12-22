package updater

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"cnb.cool/cnb/sdk/go-cnb/cnb"
	cnbapi "cnb.cool/cnb/sdk/go-cnb/cnb/types/api"
	"cnb.cool/dtapp/kai/internal/i18n"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
)

const (
	// cnbDownloadTpl：CNB 的 release 资源下载地址模板（仓库 dtapp/kai）。
	// 占位符：{tag} {file}
	cnbDownloadTpl = "https://cnb.cool/dtapp/kai/-/releases/download/{tag}/{file}"

	// cnbAPIBase：CNB OpenAPI 基地址（SDK 使用，必须带尾斜杠）。
	// 匿名访问返回 401，必须带 cnbToken 鉴权。
	cnbAPIBase = "https://api.cnb.cool/"

	// cnbRepoSlug：CNB 仓库路径（CNB 组织名为 dtapp，与 GitHub 的 dtapps 不同）。
	cnbRepoSlug = "dtapp/kai"
)

type cnbSource struct{ m *mirrorProvider }

func (s *cnbSource) Name() string { return sourceCNB }

func (s *cnbSource) List(ctx context.Context) ([]*sourceRelease, error) {
	m := s.m
	if m.cnbToken == "" {
		// 渠道不可用：返回错误交给 updater 框架（StateError + EventError），
		// 由升级窗口展示「不可用」文案，不做 panic / 退出，避免 CNB 构建缺 token 时应用异常。
		return nil, fmt.Errorf("%s", i18n.T("log.updater_cnb_token_missing"))
	}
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
	out := make([]*sourceRelease, 0, len(list))
	for _, rel := range list {
		if rel == nil {
			continue
		}
		out = append(out, convertCNBRelease(rel))
	}
	return out, nil
}

func convertCNBRelease(rel *cnbapi.Release) *sourceRelease {
	return &sourceRelease{
		ref:        rel.TagCommitish,
		tag:        rel.TagName,
		name:       rel.Name,
		body:       rel.Body,
		draft:      rel.Draft,
		prerelease: rel.Prerelease,
		summary: fmt.Sprintf("%s(draft=%t,pre=%t,commitish=%s)",
			rel.TagName, rel.Draft, rel.Prerelease, rel.TagCommitish),
	}
}

func (s *cnbSource) Resolve(ctx context.Context, req wailsupdater.CheckRequest, rel *sourceRelease, cache map[string]bool) (*sourceRelease, error) {
	m := s.m
	client, err := m.newCNBClient()
	if err != nil {
		return nil, err
	}
	// 列表不含 assets/hash，按 tag 拉详情。
	detail, detailResp, err := client.Releases.GetReleaseByTag(ctx, cnbRepoSlug, rel.tag)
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
	if detail == nil || detail.Draft {
		return nil, nil
	}
	// 详情版本也必须高于当前版本，不高于当前版本时直接结束，不请求 compare。
	if !isNewerVersion(detail.TagName, req.CurrentVersion) {
		return nil, nil
	}
	// 详情兜底：列表阶段已按分支过滤，这里再确认一次，防止列表元数据缺失/不一致。
	ok, err := m.commitOnBranch(ctx, s, detail.TagCommitish, cache)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	assets, hashes := cnbAssets(detail.Assets)
	return &sourceRelease{
		ref:         detail.TagCommitish,
		tag:         detail.TagName,
		name:        detail.Name,
		body:        detail.Body,
		htmlURL:     "",
		draft:       detail.Draft,
		prerelease:  detail.Prerelease,
		publishedAt: parseCNBTime(detail.PublishedAt),
		assets:      assets,
		assetHashes: hashes,
		summary: fmt.Sprintf("%s(draft=%t,pre=%t,commitish=%s)",
			detail.TagName, detail.Draft, detail.Prerelease, detail.TagCommitish),
	}, nil
}

func (s *cnbSource) CommitOnBranch(ctx context.Context, ref string) (bool, error) {
	if !isCommitSHA(ref) {
		// 其他分支名（dev / feature/x 等）一律不参与候选。
		return false, nil
	}
	return s.m.cnbCommitOnUpdaterBranch(ctx, ref)
}

func (s *cnbSource) DownloadCandidates(_ *wailsupdater.Release, tag, file string) ([]downloadCandidate, error) {
	var out []downloadCandidate
	if u := s.m.buildURL(cnbDownloadTpl, tag, file); u != "" {
		out = append(out,
			downloadCandidate{"dl-stats(cnb)", dlStatsProxy + u},
			downloadCandidate{"cnb", u},
		)
	}
	return out, nil
}

func (s *cnbSource) ChecksumURLs(_ *wailsupdater.Release, tag, sidecar string) []string {
	var urls []string
	if tag != "" {
		if u := s.m.buildURL(cnbDownloadTpl, tag, sidecar); u != "" {
			urls = append(urls, u)
		}
	}
	return urls
}

// newCNBClient 基于检测客户端构建 CNB SDK 客户端（复用全局 transport 与鉴权）。
func (m *mirrorProvider) newCNBClient() (*cnb.Client, error) {
	client := cnb.NewClient(m.checkClient)
	if token := strings.TrimSpace(m.cnbToken); token != "" {
		client = client.WithAuthToken(token)
	}
	return client.WithURLs(cnbAPIBase)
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
