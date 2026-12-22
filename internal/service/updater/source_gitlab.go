package updater

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cnb.cool/dtapp/kai/internal/i18n"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
	gitlab "gitlab.com/gitlab-org/api/client-go/v3"
)

const (
	// gitlabAPIBase：GitLab SDK 服务根地址（SDK 自动追加 api/v4/）。
	gitlabAPIBase = "https://gitlab.com/"

	// gitlabRepoSlug：GitLab 仓库路径。
	gitlabRepoSlug = "dtapps/kai"
)

type gitlabSource struct{ m *mirrorProvider }

func (s *gitlabSource) Name() string { return sourceGitLab }

func (s *gitlabSource) List(ctx context.Context) ([]*sourceRelease, error) {
	m := s.m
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
	out := make([]*sourceRelease, 0, len(list))
	for _, r := range list {
		if r == nil {
			continue
		}
		out = append(out, s.convert(r))
	}
	return out, nil
}

func (s *gitlabSource) convert(r *gitlab.Release) *sourceRelease {
	assets, checksumURL := gitlabReleaseAssets(r)
	extraMeta := map[string]any{}
	if checksumURL != "" {
		extraMeta["gitlab.checksum.url"] = checksumURL
	}
	prerelease := isPrereleaseTag(r.TagName)
	return &sourceRelease{
		ref:         r.TagName,
		tag:         r.TagName,
		name:        r.Name,
		body:        r.Description,
		htmlURL:     s.m.gitlabReleaseURL(r),
		draft:       r.UpcomingRelease,
		prerelease:  prerelease,
		publishedAt: gitlabReleasedAt(r),
		assets:      assets,
		extraMeta:   extraMeta,
		summary: fmt.Sprintf("%s(upcoming=%t,pre=%t,commit=%s)",
			r.TagName, r.UpcomingRelease, prerelease, r.Commit.ID),
	}
}

func (s *gitlabSource) Resolve(_ context.Context, _ wailsupdater.CheckRequest, rel *sourceRelease, _ map[string]bool) (*sourceRelease, error) {
	return rel, nil
}

func (s *gitlabSource) CommitOnBranch(ctx context.Context, ref string) (bool, error) {
	return s.m.gitlabCommitOnUpdaterBranch(ctx, ref)
}

func (s *gitlabSource) DownloadCandidates(rel *wailsupdater.Release, tag, file string) ([]downloadCandidate, error) {
	m := s.m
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
		return nil, fmt.Errorf("%s", i18n.T("log.updater_release_missing_metadata"))
	}
	return []downloadCandidate{
		{"dl-stats(gitlab)", dlStatsProxy + glURL},
	}, nil
}

func (s *gitlabSource) ChecksumURLs(rel *wailsupdater.Release, tag, sidecar string) []string {
	m := s.m
	var urls []string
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
	return urls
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
