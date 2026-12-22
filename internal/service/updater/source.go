package updater

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"cnb.cool/dtapp/kai/internal/i18n"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
	"golang.org/x/mod/semver"
)

// sourceRelease 是各更新源统一后的候选发布模型。
type sourceRelease struct {
	// id 为源内发布 ID（Gitee 拉取附件时使用）。
	id int32
	// ref 为分支校验用的引用（GitHub/CNB 为 commitish，GitLab/Gitee 为 tag）。
	ref         string
	tag         string
	name        string
	body        string
	htmlURL     string
	draft       bool
	prerelease  bool
	publishedAt time.Time
	assets      []github.ReleaseAsset
	assetHashes []string
	extraMeta   map[string]any
	// summary 为版本列表日志用的摘要，由各源按自身字段格式生成。
	summary string
}

// downloadCandidate 是一个待尝试的下载地址。
type downloadCandidate struct {
	source string
	url    string
}

// releaseSource 抽象一个更新源与公共更新流程之间的差异。
// 版本列表日志、semver 过滤与排序、分支校验循环、资产匹配、校验文件解析、
// 下载重试等公共流程由 mirrorProvider 统一处理，各源只需实现自身接口调用与策略。
type releaseSource interface {
	// Name 返回更新源标识。
	Name() string
	// List 拉取源上的原始发布列表并转换为统一候选模型（不做过滤与排序）。
	List(ctx context.Context) ([]*sourceRelease, error)
	// Resolve 在候选被选中后补齐详情（如 CNB 详情、Gitee 附件）。
	// 返回 nil 表示详情已失效（不存在、非更高版本或不属于更新分支）。
	Resolve(ctx context.Context, req wailsupdater.CheckRequest, rel *sourceRelease, cache map[string]bool) (*sourceRelease, error)
	// CommitOnBranch 校验 ref 是否属于 updaterBranch。
	CommitOnBranch(ctx context.Context, ref string) (bool, error)
	// DownloadCandidates 返回选中版本的下载候选地址（含中转地址）。
	DownloadCandidates(rel *wailsupdater.Release, tag, file string) ([]downloadCandidate, error)
	// ChecksumURLs 返回拉取校验侧车文件（如 SHA256SUMS）的候选地址。
	ChecksumURLs(rel *wailsupdater.Release, tag, sidecar string) []string
}

// releaseSource 返回当前构建对应的更新源实现。
func (m *mirrorProvider) releaseSource() releaseSource {
	switch m.selectedSource() {
	case sourceCNB:
		return &cnbSource{m: m}
	case sourceGitLab:
		return &gitlabSource{m: m}
	case sourceGitee:
		return &giteeSource{m: m}
	default:
		return &githubSource{m: m}
	}
}

// checkWithSource 按统一流程检测版本：
// 拉取原始列表 → 按当前版本/预发布开关过滤并排序 → 逐个校验分支归属 → 补齐详情 → 组装 Release。
func (m *mirrorProvider) checkWithSource(ctx context.Context, req wailsupdater.CheckRequest, src releaseSource) (*wailsupdater.Release, error) {
	list, err := src.List(ctx)
	if err != nil {
		return nil, err
	}
	slog.Info(i18n.T("log.updater_release_list",
		"Count", len(list), "Current", req.CurrentVersion, "Items", summarizeSourceReleases(list)))
	candidates := filterSourceReleases(list, req.CurrentVersion, m.preReleaseEnabled())
	slog.Info(i18n.T("log.updater_release_filtered",
		"Count", len(candidates), "Current", req.CurrentVersion, "Items", summarizeSourceReleases(candidates)))
	if len(candidates) == 0 {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	cache := make(map[string]bool)
	var picked *sourceRelease
	for _, c := range candidates {
		ok, err := m.commitOnBranch(ctx, src, c.ref, cache)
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
	slog.Info(i18n.T("log.updater_release_picked", "Tag", picked.tag))
	picked, err = src.Resolve(ctx, req, picked, cache)
	if err != nil {
		return nil, err
	}
	if picked == nil {
		slog.Info(i18n.T("log.updater_release_none"))
		return nil, nil
	}
	out, err := m.buildRelease(ctx, req, picked.tag, picked.name, picked.body, picked.htmlURL,
		picked.draft, picked.publishedAt, picked.assets, picked.assetHashes, picked.extraMeta)
	if err != nil || out == nil {
		return out, err
	}
	out.Channel = releaseChannel(picked.prerelease)
	return out, nil
}

// commitOnBranch 判断 ref 是否属于更新分支，cache 在同一次检测内复用 compare 结果。
func (m *mirrorProvider) commitOnBranch(ctx context.Context, src releaseSource, ref string, cache map[string]bool) (bool, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return false, nil
	}
	if isUpdaterBranchName(ref) {
		return true, nil
	}
	if ok, hit := cache[ref]; hit {
		return ok, nil
	}
	ok, err := src.CommitOnBranch(ctx, ref)
	if err != nil {
		return false, err
	}
	cache[ref] = ok
	return ok, nil
}

// filterSourceReleases 过滤非草稿、semver 合法且高于当前版本的候选，
// includePrerelease 为 false 时排除预发布；结果按 semver 从高到低排序。
func filterSourceReleases(list []*sourceRelease, currentVersion string, includePrerelease bool) []*sourceRelease {
	var out []*sourceRelease
	for _, rel := range list {
		if rel == nil {
			continue
		}
		if rel.draft {
			continue
		}
		if !includePrerelease && rel.prerelease {
			continue
		}
		if !isNewerVersion(rel.tag, currentVersion) {
			continue
		}
		out = append(out, rel)
	}
	slices.SortStableFunc(out, func(a, b *sourceRelease) int {
		return semver.Compare(canonicalSemver(b.tag), canonicalSemver(a.tag))
	})
	return out
}

// summarizeSourceReleases 拼出版本列表日志用的摘要，空列表返回 "-"。
func summarizeSourceReleases(list []*sourceRelease) string {
	if len(list) == 0 {
		return "-"
	}
	items := make([]string, 0, len(list))
	for _, r := range list {
		if r == nil {
			items = append(items, "<nil>")
			continue
		}
		if r.summary != "" {
			items = append(items, r.summary)
			continue
		}
		items = append(items, r.tag)
	}
	return strings.Join(items, ", ")
}
