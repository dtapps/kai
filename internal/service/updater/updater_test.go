package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	cnbapi "cnb.cool/cnb/sdk/go-cnb/cnb/types/api"
	"cnb.cool/dtapp/kai/internal/buildinfo"
	"cnb.cool/dtapp/kai/internal/i18n"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
)

// withRepoSource 临时改写构建来源（升级渠道完全由它决定），用例结束自动还原。
func withRepoSource(t *testing.T, source string) {
	t.Helper()
	old := buildinfo.RepoSource
	buildinfo.RepoSource = source
	t.Cleanup(func() { buildinfo.RepoSource = old })
}

func TestMirrorProviderUsesConfiguredSource(t *testing.T) {
	oldLocale := i18n.GetLocale()
	t.Cleanup(func() { i18n.SetLocale(oldLocale) })

	for _, locale := range []string{"zh-CN", "en-US"} {
		for _, source := range []string{sourceGitHub, sourceCNB} {
			t.Run(locale+"/"+source, func(t *testing.T) {
				i18n.SetLocale(locale)
				withRepoSource(t, source)
				var requested []string
				client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					requested = append(requested, req.URL.String())
					if req.URL.Hostname() == "dl-stats.dtapp.net" {
						parsed, err := url.Parse(strings.TrimPrefix(req.URL.String(), dlStatsCNBProxy))
						if err != nil || parsed.Hostname() != "cnb.cool" {
							t.Fatalf("CNB proxy target = %s", req.URL)
						}
						server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							_, _ = io.WriteString(w, "update-package")
						}))
						defer server.Close()
						base, _ := url.Parse(server.URL)
						rewritten := *req.URL
						rewritten.Scheme, rewritten.Host = base.Scheme, base.Host
						proxied := req.Clone(req.Context())
						proxied.URL = &rewritten
						return http.DefaultTransport.RoundTrip(proxied)
					}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch {
						case strings.Contains(r.URL.Path, "/releases/latest"):
							if req.URL.Hostname() == "api.cnb.cool" {
								writeCNBRelease(t, w)
								return
							}
							writeGitHubRelease(t, w)
						case strings.HasSuffix(r.URL.Path, "/releases"):
							// CNB / GitHub 的 releases 列表接口：返回单个 v2.0.0 稳定版（含资产）。
							_, _ = io.WriteString(w, `[{"tag_name":"v2.0.0","name":"2.0.0","tag_commitish":"main","target_commitish":"main","published_at":"2026-11-01T10:00:00Z","assets":[{"name":"updater-test-darwin-arm64.zip","size":14}]}]`)
						case strings.Contains(r.URL.Path, "/releases/tags/"):
							writeCNBRelease(t, w)
						case strings.HasSuffix(r.URL.Path, "/releases/assets/1"), strings.HasSuffix(r.URL.Path, "/SHA256SUMS"):
							writeChecksum(t, w)
						case strings.Contains(r.URL.Path, "releases/download"):
							_, _ = io.WriteString(w, "update-package")
						default:
							http.NotFound(w, r)
						}
					}))
					defer server.Close()
					rewritten := *req.URL
					base, err := url.Parse(server.URL)
					if err != nil {
						t.Fatal(err)
					}
					rewritten.Scheme = base.Scheme
					rewritten.Host = base.Host
					proxied := req.Clone(req.Context())
					proxied.URL = &rewritten
					return http.DefaultTransport.RoundTrip(proxied)
				})}
				m := &mirrorProvider{
					checkClient:  client,
					client:       client,
					cnbToken:     "test-token",
					githubToken:  "test-token",
					repo:         "dtapps/kai",
					assetMatcher: testAssetMatcher,
				}

				rel, err := m.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"})
				if err != nil {
					t.Fatal(err)
				}
				if rel == nil || rel.Version != "2.0.0" {
					t.Fatalf("Release = %+v, want 2.0.0", rel)
				}
				var dst bytes.Buffer
				if err := m.Download(context.Background(), rel, &dst, nil); err != nil {
					t.Fatal(err)
				}
				if dst.String() != "update-package" {
					t.Fatalf("Downloaded = %q", dst.String())
				}

				expectedHost := "api.github.com"
				otherHost := "cnb.cool"
				if source == sourceCNB {
					expectedHost, otherHost = "api.cnb.cool", "github.com"
				}
				if len(requested) == 0 || !strings.Contains(requested[0], expectedHost) {
					t.Fatalf("Requests = %v, want first request to %s", requested, expectedHost)
				}
				for _, raw := range requested {
					parsed, err := url.Parse(raw)
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(parsed.Hostname(), otherHost) {
						t.Fatalf("Request crossed configured source: %s", raw)
					}
				}
			})
		}
	}
}

func TestMirrorProviderCNBWithoutTokenReportsUnavailable(t *testing.T) {
	withRepoSource(t, sourceCNB)
	var requested bool
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requested = true
		return nil, io.ErrUnexpectedEOF
	})}
	m := &mirrorProvider{checkClient: client, client: client, repo: "dtapps/kai"}
	if _, err := m.Check(context.Background(), wailsupdater.CheckRequest{}); err == nil {
		t.Fatal("CNB 构建缺 token 时应返回渠道不可用错误")
	}
	if requested {
		t.Fatal("CNB without token must not make a request")
	}
}

func TestMirrorProviderRejectsCrossSourceRelease(t *testing.T) {
	withRepoSource(t, sourceCNB)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Hostname(), "cnb.cool") || strings.Contains(req.URL.Hostname(), "dtapp.net") {
			return nil, io.ErrUnexpectedEOF
		}
		t.Fatalf("unexpected GitHub request to %s", req.URL)
		return nil, io.ErrUnexpectedEOF
	})}
	m := &mirrorProvider{checkClient: client, client: client, repo: "dtapps/kai"}
	rel := &wailsupdater.Release{
		Artifact: wailsupdater.Artifact{Filename: "updater-test-darwin-arm64.zip"},
		Metadata: map[string]any{
			"github.release.tag": "v2.0.0",
			"github.asset.url":   "https://github.com/dtapps/kai/releases/download/v2.0.0/updater-test-darwin-arm64.zip",
		},
	}
	if err := m.Download(context.Background(), rel, io.Discard, nil); err == nil {
		t.Fatal("CNB must build its own download URL instead of using the GitHub asset URL")
	}
}

func TestMirrorProviderCNBStableDetection(t *testing.T) {
	withRepoSource(t, sourceCNB)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() != "api.cnb.cool" && req.URL.Hostname() != "cnb.cool" {
			t.Fatalf("CNB stable check crossed source: %s", req.URL)
		}
		body := strings.Repeat("a", 64) + "  updater-test-darwin-arm64.zip\n"
		switch {
		case strings.Contains(req.URL.Path, "/releases/tags/") || strings.HasSuffix(req.URL.Path, "/releases/latest"):
			body = `{"tag_name":"v2.0.0","name":"2.0.0","tag_commitish":"main","assets":[{"name":"updater-test-darwin-arm64.zip","size":14}]}`
		case strings.HasSuffix(req.URL.Path, "/releases"):
			// CNB 稳定版检测走 ListReleases + 按 tag 拉详情（对齐 certflow）。
			body = `[{"tag_name":"v2.0.0","name":"2.0.0","tag_commitish":"main","published_at":"2026-11-01T10:00:00Z"}]`
		case !strings.HasSuffix(req.URL.Path, "/SHA256SUMS"):
			t.Fatalf("unexpected request: %s", req.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})}
	m := &mirrorProvider{
		checkClient:  client,
		client:       client,
		repo:         "dtapps/kai",
		cnbToken:     "test-token",
		assetMatcher: testAssetMatcher,
	}

	rel, err := m.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if rel == nil || rel.Version != "2.0.0" || rel.Channel != "stable" {
		t.Fatalf("Release = %+v, want stable 2.0.0", rel)
	}
}

func TestPickNewestCNBRelease(t *testing.T) {
	rels := []*cnbapi.Release{
		{TagName: "v1.0.0", TagCommitish: "main"},
		{TagName: "v2.0.0-rc.1", TagCommitish: "main", Prerelease: true},
		{TagName: "v2.0.0-rc.2", TagCommitish: "main", Prerelease: true},
		{TagName: "v2.0.0", TagCommitish: "main", Draft: true},
		{TagName: "v2.0.0-nightly.20261214", TagCommitish: "main", Prerelease: true},
	}
	// 稳定通道：排除预发布与草稿，v1.0.0 不高于 v1.0.0 → 无更新。
	if rel, ok := pickNewestCNBRelease(rels, "v1.0.0", false); ok {
		t.Fatalf("stable channel picked %+v, want none", rel)
	}
	// 预发布通道：取 semver 最高的候选（semver 规则下 rc.2 > rc.1 > nightly）。
	rel, ok := pickNewestCNBRelease(rels, "v1.0.0", true)
	if !ok || rel.TagName != "v2.0.0-rc.2" {
		t.Fatalf("prerelease channel picked %+v, want v2.0.0-rc.2", rel)
	}
	// 草稿不参与候选。
	rels = append(rels, &cnbapi.Release{TagName: "v3.0.0", TagCommitish: "main", Draft: true})
	if rel, ok := pickNewestCNBRelease(rels, "v1.0.0", true); !ok || rel.TagName != "v2.0.0-rc.2" {
		t.Fatalf("draft leaked: %+v", rel)
	}
}

func TestPickNewestCNBReleaseIgnoresOtherBranches(t *testing.T) {
	rels := []*cnbapi.Release{
		{TagName: "v1.2.0", TagCommitish: "main"},
		{TagName: "v9.0.0", TagCommitish: "dev"},
		{TagName: "v9.1.0-beta.1", TagCommitish: "feature/x", Prerelease: true},
		{TagName: "v8.0.0"}, // 无分支元数据，一律不参与
	}
	if rel, ok := pickNewestCNBRelease(rels, "v1.0.0", true); !ok || rel.TagName != "v1.2.0" {
		t.Fatalf("picked %+v, want main-only v1.2.0", rel)
	}
}

func TestMirrorProviderGitHubIgnoresOtherBranches(t *testing.T) {
	withRepoSource(t, sourceGitHub)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"tag_name":"v9.0.0","target_commitish":"dev","assets":[]}`
		if strings.HasSuffix(req.URL.Path, "/releases") {
			body = `[{"tag_name":"v9.0.0","target_commitish":"dev"}]`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	m := &mirrorProvider{checkClient: client, client: client, repo: "dtapps/kai"}
	req := wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"}

	// 稳定通道：releases/latest 目标分支非 main。
	rel, err := m.Check(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if rel != nil {
		t.Fatalf("non-main latest should be ignored, got %+v", rel)
	}
	// 预发布通道：列表里只有非 main 的高版本。
	m.prerelease = func() bool { return true }
	rel, err = m.Check(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if rel != nil {
		t.Fatalf("non-main prerelease should be ignored, got %+v", rel)
	}
}

func TestMirrorProviderGitHubCheckUsesCheckClient(t *testing.T) {
	withRepoSource(t, sourceGitHub)
	downloadCalled := false
	checkClient := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	})}
	downloadClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		downloadCalled = true
		return nil, io.ErrUnexpectedEOF
	})}
	m := &mirrorProvider{
		checkClient:  checkClient,
		client:       downloadClient,
		repo:         "dtapps/kai",
		assetMatcher: testAssetMatcher,
	}
	if _, err := m.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"}); err == nil {
		t.Fatal("Check should return the check client's error")
	}
	if downloadCalled {
		t.Fatal("GitHub detection must not use the download client")
	}
}

func TestMirrorProviderChecksumStaysOnConfiguredSource(t *testing.T) {
	withRepoSource(t, sourceGitHub)
	var requested []string
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requested = append(requested, req.URL.String())
		if req.URL.Hostname() != "github.com" {
			t.Fatalf("GitHub checksum crossed source: %s", req.URL)
		}
		body := strings.Repeat("a", 64) + "  updater-test-darwin-arm64.zip\n"
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	m := &mirrorProvider{
		checkClient: client,
		client:      client,
		repo:        "dtapps/kai",
	}
	rel := &wailsupdater.Release{
		Artifact: wailsupdater.Artifact{Filename: "updater-test-darwin-arm64.zip"},
		Metadata: map[string]any{
			"github.release.tag": "v2.0.0",
			"github.asset.url":   "https://cnb.cool/dtapp/kai/-/releases/download/v2.0.0/updater-test-darwin-arm64.zip",
		},
	}
	if _, ok := m.fetchChecksumViaMirror(context.Background(), rel, "SHA256SUMS"); !ok {
		t.Fatal("GitHub checksum should be fetched from GitHub")
	}
	if len(requested) != 1 {
		t.Fatalf("Requests = %v, want one GitHub checksum request", requested)
	}
}

func testAssetMatcher(req wailsupdater.CheckRequest, assets []github.ReleaseAsset) int {
	for i, asset := range assets {
		if strings.Contains(asset.Name, req.Platform) && strings.Contains(asset.Name, req.Arch) {
			return i
		}
	}
	return -1
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func writeGitHubRelease(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"tag_name":          "v2.0.0",
		"target_commitish": "main",
		"name":             "2.0.0",
		"assets": []any{map[string]any{
			"name":                 "updater-test-darwin-arm64.zip",
			"browser_download_url": "https://github.com/dtapps/kai/releases/download/v2.0.0/updater-test-darwin-arm64.zip",
			"size":                 len("update-package"),
		}, map[string]any{
			"name": "SHA256SUMS",
			"url":  "https://api.github.com/repos/dtapps/kai/releases/assets/1",
		}},
	})
}

func writeCNBRelease(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"tag_name":             "v2.0.0",
		"tag_commitish":        "main",
		"name":                 "2.0.0",
		"published_at":         time.Now().UTC(),
		"html_url":             "https://cnb.cool/dtapp/kai/-/releases/tag/v2.0.0",
		"browser_download_url": "https://cnb.cool/dtapp/kai/-/releases/download/v2.0.0/updater-test-darwin-arm64.zip",
		"assets": []any{map[string]any{
			"name":                 "updater-test-darwin-arm64.zip",
			"browser_download_url": "https://cnb.cool/dtapp/kai/-/releases/download/v2.0.0/updater-test-darwin-arm64.zip",
			"size":                 len("update-package"),
			"hash_value":           strings.Repeat("0", 64),
		}, map[string]any{
			"name": "SHA256SUMS",
		}},
	})
}

func writeChecksum(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	_, _ = io.WriteString(w, strings.Repeat("0", 64)+"  updater-test-darwin-arm64.zip\n")
}
