package updater

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cnb.cool/dtapp/kai/internal/i18n"
	githubsdk "github.com/google/go-github/v94/github"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
)

type githubSource struct{ m *mirrorProvider }

func (s *githubSource) Name() string { return sourceGitHub }

func (s *githubSource) List(ctx context.Context) ([]*sourceRelease, error) {
	m := s.m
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
	out := make([]*sourceRelease, 0, len(list))
	for _, r := range list {
		if r == nil {
			continue
		}
		out = append(out, convertGitHubRelease(r))
	}
	return out, nil
}

func convertGitHubRelease(r *githubsdk.RepositoryRelease) *sourceRelease {
	return &sourceRelease{
		ref:         r.GetTargetCommitish(),
		tag:         r.GetTagName(),
		name:        r.GetName(),
		body:        r.GetBody(),
		htmlURL:     r.GetHTMLURL(),
		draft:       r.GetDraft(),
		prerelease:  r.GetPrerelease(),
		publishedAt: githubPublishedAt(r),
		assets:      githubAssets(r.Assets),
		summary: fmt.Sprintf("%s(draft=%t,pre=%t,commitish=%s)",
			r.GetTagName(), r.GetDraft(), r.GetPrerelease(), r.GetTargetCommitish()),
	}
}

func (s *githubSource) Resolve(_ context.Context, _ wailsupdater.CheckRequest, rel *sourceRelease, _ map[string]bool) (*sourceRelease, error) {
	return rel, nil
}

func (s *githubSource) CommitOnBranch(ctx context.Context, ref string) (bool, error) {
	if !isCommitSHA(ref) {
		// 其他分支名（dev / feature/x 等）一律不参与候选。
		return false, nil
	}
	return s.m.githubCommitOnUpdaterBranch(ctx, ref)
}

func (s *githubSource) DownloadCandidates(rel *wailsupdater.Release, tag, file string) ([]downloadCandidate, error) {
	m := s.m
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
		return nil, fmt.Errorf("%s", i18n.T("log.updater_release_missing_metadata"))
	}
	return []downloadCandidate{
		{"dl-stats(github)", dlStatsProxy + ghURL},
		{"github", ghURL},
	}, nil
}

func (s *githubSource) ChecksumURLs(rel *wailsupdater.Release, tag, sidecar string) []string {
	m := s.m
	var urls []string
	// GitHub：官方资产 URL 目录替换 / 标准仓库地址。
	if ghURL, _ := rel.Metadata["github.asset.url"].(string); isGitHubURL(ghURL) {
		if idx := strings.LastIndex(ghURL, "/"); idx >= 0 {
			urls = append(urls, ghURL[:idx+1]+sidecar)
		}
	}
	if tag != "" && m.repo != "" {
		urls = append(urls, fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", m.repo, tag, sidecar))
	}
	return urls
}

// newGitHubClient 基于检测客户端构建 GitHub SDK 客户端（复用全局 transport 与鉴权）。
func (m *mirrorProvider) newGitHubClient() (*githubsdk.Client, error) {
	base := strings.TrimRight(m.baseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	opts := []githubsdk.ClientOptionsFunc{
		githubsdk.WithURLs(&base, nil),
	}
	if m.checkClient != nil {
		opts = append(opts, githubsdk.WithTimeout(m.checkClient.Timeout))
		if m.checkClient.Transport != nil {
			opts = append(opts, githubsdk.WithTransport(m.checkClient.Transport))
		}
	}
	if m.githubToken != "" {
		opts = append(opts, githubsdk.WithAuthToken(m.githubToken))
	}
	return githubsdk.NewClient(opts...)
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

func isGitHubURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && (parsed.Hostname() == "github.com" || strings.HasSuffix(parsed.Hostname(), ".github.com") || parsed.Hostname() == "objects.githubusercontent.com")
}
