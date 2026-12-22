package updater

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cnb.cool/dtapp/kai/internal/i18n"
	giteeadapter "gitee.com/sdk/golang-sdk-v5/adapter"
	giteeclient "gitee.com/sdk/golang-sdk-v5/client"
	giteerepositories "gitee.com/sdk/golang-sdk-v5/client/repositories"
	giteemodels "gitee.com/sdk/golang-sdk-v5/models"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
)

const (
	// giteeRepoSlug：Gitee 仓库路径。
	giteeRepoSlug = "dtapps/kai"
)

type giteeSource struct{ m *mirrorProvider }

func (s *giteeSource) Name() string { return sourceGitee }

func (s *giteeSource) List(ctx context.Context) ([]*sourceRelease, error) {
	m := s.m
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
	out := make([]*sourceRelease, 0, len(listResp.Payload))
	for _, r := range listResp.Payload {
		if r == nil {
			continue
		}
		out = append(out, s.convert(r))
	}
	return out, nil
}

func (s *giteeSource) convert(r *giteemodels.Release) *sourceRelease {
	prerelease := r.Prerelease || isPrereleaseTag(r.TagName)
	return &sourceRelease{
		id:          r.ID,
		ref:         r.TagName,
		tag:         r.TagName,
		name:        r.Name,
		body:        r.Body,
		htmlURL:     s.m.giteeReleaseURL(r),
		prerelease:  prerelease,
		publishedAt: giteeReleasedAt(r),
		summary: fmt.Sprintf("%s(pre=%t,id=%d,commit=%s)",
			r.TagName, r.Prerelease, r.ID, r.TargetCommitish),
	}
}

func (s *giteeSource) Resolve(ctx context.Context, _ wailsupdater.CheckRequest, rel *sourceRelease, _ map[string]bool) (*sourceRelease, error) {
	assets, checksumURL, err := s.m.giteeReleaseAssets(ctx, s.m.newGiteeClient(), rel.id)
	if err != nil {
		return nil, err
	}
	resolved := *rel
	resolved.assets = assets
	resolved.extraMeta = map[string]any{}
	for k, v := range rel.extraMeta {
		resolved.extraMeta[k] = v
	}
	if checksumURL != "" {
		resolved.extraMeta["gitee.checksum.url"] = checksumURL
	}
	return &resolved, nil
}

func (s *giteeSource) CommitOnBranch(ctx context.Context, ref string) (bool, error) {
	return s.m.giteeCommitOnUpdaterBranch(ctx, ref)
}

func (s *giteeSource) DownloadCandidates(rel *wailsupdater.Release, tag, file string) ([]downloadCandidate, error) {
	m := s.m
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
		return nil, fmt.Errorf("%s", i18n.T("log.updater_release_missing_metadata"))
	}
	return []downloadCandidate{
		{"dl-stats(gitee)", dlStatsProxy + gtURL},
	}, nil
}

func (s *giteeSource) ChecksumURLs(rel *wailsupdater.Release, tag, sidecar string) []string {
	m := s.m
	var urls []string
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
	return urls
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

func (m *mirrorProvider) giteeReleaseAssets(ctx context.Context, client *giteeclient.Gitee, releaseID int32) ([]github.ReleaseAsset, string, error) {
	if releaseID == 0 {
		return nil, "", nil
	}
	owner, name := m.giteeOwnerRepo()
	page, perPage := int32(1), int32(100)
	params := giteerepositories.NewGetReleasesReleaseIDAttachFilesParamsWithContext(ctx)
	params.SetOwner(owner)
	params.SetRepo(name)
	params.SetReleaseID(releaseID)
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
