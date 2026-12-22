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
	giteemodels "gitee.com/sdk/golang-sdk-v5/models"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
	gitlab "gitlab.com/gitlab-org/api/client-go/v3"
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
		for _, source := range []string{sourceGitHub, sourceCNB, sourceGitLab, sourceGitee} {
			t.Run(locale+"/"+source, func(t *testing.T) {
				i18n.SetLocale(locale)
				withRepoSource(t, source)
				var requested []string
				client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					requested = append(requested, req.URL.String())
					if req.URL.Hostname() == "dl-stats.dtapp.net" {
						parsed, err := url.Parse(strings.TrimPrefix(req.URL.String(), dlStatsProxy))
						wantHost := "github.com"
						switch source {
						case sourceCNB:
							wantHost = "cnb.cool"
						case sourceGitLab:
							wantHost = "gitlab.com"
						case sourceGitee:
							wantHost = "gitee.com"
						}
						if err != nil || parsed.Hostname() != wantHost {
							t.Fatalf("proxy target = %s, want %s", req.URL, wantHost)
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
						if strings.Contains(r.URL.Path, "/api/v4/projects/") {
							switch {
							case strings.HasSuffix(r.URL.Path, "/repository/compare"):
								_, _ = io.WriteString(w, `{"commits":[],"compare_same_ref":false}`)
							case strings.HasSuffix(r.URL.Path, "/releases"):
								_, _ = io.WriteString(w, `[{"tag_name":"v2.0.0","name":"2.0.0","released_at":"2026-11-01T10:00:00Z","assets":{"links":[{"name":"updater-test-darwin-arm64.zip","direct_asset_url":"https://gitlab.com/dtapps/kai/-/releases/v2.0.0/downloads/updater-test-darwin-arm64.zip"},{"name":"SHA256SUMS","direct_asset_url":"https://gitlab.com/dtapps/kai/-/releases/v2.0.0/downloads/SHA256SUMS"}]}}]`)
							case strings.HasSuffix(r.URL.Path, "/SHA256SUMS"):
								writeChecksum(t, w)
							case strings.Contains(r.URL.Path, "/downloads/"):
								_, _ = io.WriteString(w, "update-package")
							default:
								http.NotFound(w, r)
							}
							return
						}
						if strings.Contains(r.URL.Path, "/api/v5/repos/") {
							w.Header().Set("Content-Type", "application/json")
							switch {
							case strings.Contains(r.URL.Path, "/compare/"):
								_, _ = io.WriteString(w, `{"commits":[]}`)
							case strings.HasSuffix(r.URL.Path, "/attach_files"):
								_, _ = io.WriteString(w, `[{"id":1,"name":"updater-test-darwin-arm64.zip","size":14,"browser_download_url":"https://gitee.com/dtapps/kai/releases/download/v2.0.0/updater-test-darwin-arm64.zip"},{"id":2,"name":"SHA256SUMS","size":70,"browser_download_url":"https://gitee.com/dtapps/kai/releases/download/v2.0.0/SHA256SUMS"}]`)
							case strings.HasSuffix(r.URL.Path, "/releases"):
								_, _ = io.WriteString(w, `[{"id":1,"tag_name":"v2.0.0","name":"2.0.0","body":"notes","created_at":"2026-11-01T10:00:00Z","target_commitish":"main"}]`)
							case strings.HasSuffix(r.URL.Path, "/SHA256SUMS"):
								writeChecksum(t, w)
							case strings.Contains(r.URL.Path, "/releases/download/"):
								_, _ = io.WriteString(w, "update-package")
							default:
								http.NotFound(w, r)
							}
							return
						}
						switch {
						case strings.Contains(r.URL.Path, "/releases/latest"):
							if req.URL.Hostname() == "api.cnb.cool" {
								writeCNBRelease(t, w)
								return
							}
							writeGitHubRelease(t, w)
						case strings.Contains(r.URL.Path, "/compare/"):
							writeCompare(w)
						case strings.HasSuffix(r.URL.Path, "/releases"):
							// CNB / GitHub 的 releases 列表接口：返回单个 v2.0.0 稳定版（含资产）。
							_, _ = io.WriteString(w, `[{"tag_name":"v2.0.0","name":"2.0.0","tag_commitish":"`+testMainSHA+`","target_commitish":"`+testMainSHA+`","published_at":"2026-11-01T10:00:00Z","assets":[{"name":"updater-test-darwin-arm64.zip","size":14}]}]`)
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
					gitlabToken:  "test-token",
					giteeToken:   "test-token",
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
				switch source {
				case sourceCNB:
					expectedHost, otherHost = "api.cnb.cool", "github.com"
				case sourceGitLab:
					expectedHost, otherHost = "gitlab.com", "github.com"
				case sourceGitee:
					expectedHost, otherHost = "gitee.com", "github.com"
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
		case strings.Contains(req.URL.Path, "/compare/"):
			body = `{"merge_base_commit":{"sha":"` + testMainSHA + `"}}`
		case strings.Contains(req.URL.Path, "/releases/tags/") || strings.HasSuffix(req.URL.Path, "/releases/latest"):
			body = `{"tag_name":"v2.0.0","name":"2.0.0","tag_commitish":"` + testMainSHA + `","assets":[{"name":"updater-test-darwin-arm64.zip","size":14}]}`
		case strings.HasSuffix(req.URL.Path, "/releases"):
			// CNB 稳定版检测走 ListReleases + 按 tag 拉详情。
			body = `[{"tag_name":"v2.0.0","name":"2.0.0","tag_commitish":"` + testMainSHA + `","published_at":"2026-11-01T10:00:00Z"}]`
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

func TestCNBReleaseCandidates(t *testing.T) {
	rels := []*sourceRelease{
		convertCNBRelease(&cnbapi.Release{TagName: "v1.0.0", TagCommitish: testMainSHA}),
		convertCNBRelease(&cnbapi.Release{TagName: "v2.0.0-rc.1", TagCommitish: testMainSHA, Prerelease: true}),
		convertCNBRelease(&cnbapi.Release{TagName: "v2.0.0-rc.2", TagCommitish: testMainSHA, Prerelease: true}),
		convertCNBRelease(&cnbapi.Release{TagName: "v2.0.0", TagCommitish: testMainSHA, Draft: true}),
		convertCNBRelease(&cnbapi.Release{TagName: "v2.0.0-nightly.20261214", TagCommitish: testMainSHA, Prerelease: true}),
		nil,
	}
	// 稳定通道：排除预发布与草稿，v1.0.0 不高于当前版本 → 无候选。
	if got := filterSourceReleases(rels, "v1.0.0", false); len(got) != 0 {
		t.Fatalf("stable candidates = %+v, want none", got)
	}
	// 预发布通道：按 semver 从高到低排序（rc.2 > rc.1 > nightly）。
	got := filterSourceReleases(rels, "v1.0.0", true)
	want := []string{"v2.0.0-rc.2", "v2.0.0-rc.1", "v2.0.0-nightly.20261214"}
	if len(got) != len(want) {
		t.Fatalf("prerelease candidates = %+v, want %v", got, want)
	}
	for i, tag := range want {
		if got[i].tag != tag {
			t.Fatalf("candidate[%d] = %s, want %s", i, got[i].tag, tag)
		}
	}
	// 草稿不参与候选。
	rels = append(rels, convertCNBRelease(&cnbapi.Release{TagName: "v3.0.0", TagCommitish: testMainSHA, Draft: true}))
	got = filterSourceReleases(rels, "v1.0.0", true)
	if len(got) == 0 || got[0].tag != "v2.0.0-rc.2" {
		t.Fatalf("draft leaked: %+v", got)
	}
	for _, rel := range got {
		if rel.tag == "v3.0.0" {
			t.Fatalf("draft leaked: %+v", rel)
		}
	}
}

func TestMirrorProviderCNBIgnoresOtherBranches(t *testing.T) {
	withRepoSource(t, sourceCNB)
	otherSHA := strings.Repeat("f", 40)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/compare/"):
			mergeBase := otherSHA
			if strings.Contains(req.URL.Path, testMainSHA) {
				mergeBase = testMainSHA
			}
			body = `{"merge_base_commit":{"sha":"` + mergeBase + `"}}`
		case strings.HasSuffix(req.URL.Path, "/releases"):
			body = `[
				{"tag_name":"v9.0.0","tag_commitish":"` + testDevSHA + `","published_at":"2026-11-01T10:00:00Z"},
				{"tag_name":"v8.0.0-beta.1","tag_commitish":"feature/x","prerelease":true},
				{"tag_name":"v7.0.0"},
				{"tag_name":"v1.2.0","tag_commitish":"` + testMainSHA + `","published_at":"2026-11-01T10:00:00Z"}
			]`
		case strings.Contains(req.URL.Path, "/releases/tags/"):
			body = `{"tag_name":"v1.2.0","name":"1.2.0","tag_commitish":"` + testMainSHA + `","assets":[{"name":"updater-test-darwin-arm64.zip","size":14}]}`
		case strings.HasSuffix(req.URL.Path, "/SHA256SUMS"):
			body = strings.Repeat("a", 64) + "  updater-test-darwin-arm64.zip\n"
		default:
			t.Fatalf("unexpected request: %s", req.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	m := &mirrorProvider{
		checkClient:  client,
		client:       client,
		repo:         "dtapps/kai",
		cnbToken:     "test-token",
		assetMatcher: testAssetMatcher,
		prerelease:   func() bool { return true },
	}
	rel, err := m.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if rel == nil || rel.Version != "1.2.0" {
		t.Fatalf("Release = %+v, want main-only v1.2.0", rel)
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

func TestMirrorProviderGitHubCommitishValidatedByCompare(t *testing.T) {
	withRepoSource(t, sourceGitHub)
	otherSHA := strings.Repeat("f", 40)
	var compared []string
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/compare/"):
			compared = append(compared, req.URL.Path)
			if strings.Contains(req.URL.Path, testMainSHA) {
				body = `{"status":"ahead","merge_base_commit":{"sha":"` + testMainSHA + `"}}`
			} else {
				body = `{"status":"behind","merge_base_commit":{"sha":"` + otherSHA + `"}}`
			}
		case strings.HasSuffix(req.URL.Path, "/releases"):
			body = `[
				{"tag_name":"v9.0.0","target_commitish":"` + testDevSHA + `"},
				{"tag_name":"v2.0.0","target_commitish":"` + testMainSHA + `","name":"2.0.0","assets":[{"name":"updater-test-darwin-arm64.zip","size":14}]}
			]`
		case strings.HasSuffix(req.URL.Path, "/SHA256SUMS"):
			body = strings.Repeat("a", 64) + "  updater-test-darwin-arm64.zip\n"
		default:
			t.Fatalf("unexpected request: %s", req.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	m := &mirrorProvider{checkClient: client, client: client, repo: "dtapps/kai", assetMatcher: testAssetMatcher}
	rel, err := m.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if rel == nil || rel.Version != "2.0.0" {
		t.Fatalf("Release = %+v, want main-only v2.0.0", rel)
	}
	if len(compared) != 2 {
		t.Fatalf("compare requests = %v, want both SHA candidates validated", compared)
	}
	if !strings.Contains(compared[0], testDevSHA+"...main") || !strings.Contains(compared[1], testMainSHA+"...main") {
		t.Fatalf("compare requests = %v, want high-to-low with ...main", compared)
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

func TestMirrorProviderSkipsCompareForNonNewerReleases(t *testing.T) {
	for _, source := range []string{sourceGitHub, sourceCNB, sourceGitLab, sourceGitee} {
		t.Run(source, func(t *testing.T) {
			withRepoSource(t, source)
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				var body string
				switch {
				case strings.Contains(req.URL.Path, "/compare/"):
					t.Fatalf("non-newer release must not trigger compare: %s", req.URL)
				case strings.HasSuffix(req.URL.Path, "/repository/compare"):
					t.Fatalf("non-newer release must not trigger compare: %s", req.URL)
				case strings.HasSuffix(req.URL.Path, "/releases"):
					switch source {
					case sourceCNB:
						body = `[
							{"tag_name":"v1.0.0","tag_commitish":"` + testMainSHA + `","published_at":"2026-11-01T10:00:00Z"},
							{"tag_name":"v0.9.0","tag_commitish":"` + testDevSHA + `","published_at":"2026-10-01T10:00:00Z"}
						]`
					case sourceGitLab:
						body = `[
							{"tag_name":"v1.0.0","released_at":"2026-11-01T10:00:00Z"},
							{"tag_name":"v0.9.0","released_at":"2026-10-01T10:00:00Z"}
						]`
					case sourceGitee:
						body = `[
							{"id":1,"tag_name":"v1.0.0","created_at":"2026-11-01T10:00:00Z"},
							{"id":2,"tag_name":"v0.9.0","created_at":"2026-10-01T10:00:00Z"}
						]`
					default:
						body = `[
							{"tag_name":"v1.0.0","target_commitish":"` + testMainSHA + `"},
							{"tag_name":"v0.9.0","target_commitish":"` + testDevSHA + `"}
						]`
					}
				default:
					t.Fatalf("unexpected request: %s", req.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}
			m := &mirrorProvider{
				checkClient:  client,
				client:       client,
				repo:         "dtapps/kai",
				cnbToken:     "test-token",
				gitlabToken:  "test-token",
				assetMatcher: testAssetMatcher,
				prerelease:   func() bool { return true },
			}
			rel, err := m.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"})
			if err != nil {
				t.Fatal(err)
			}
			if rel != nil {
				t.Fatalf("Release = %+v, want none", rel)
			}
		})
	}
}

func TestGitLabReleaseCandidates(t *testing.T) {
	src := &gitlabSource{m: &mirrorProvider{}}
	rels := []*sourceRelease{
		src.convert(&gitlab.Release{TagName: "v1.0.0"}),
		src.convert(&gitlab.Release{TagName: "v2.0.0-rc.1"}),
		src.convert(&gitlab.Release{TagName: "v2.0.0-rc.2"}),
		src.convert(&gitlab.Release{TagName: "v2.0.0", UpcomingRelease: true}),
		src.convert(&gitlab.Release{TagName: "v2.0.0-nightly.20261214"}),
		src.convert(&gitlab.Release{TagName: "not-semver"}),
		nil,
	}
	if got := filterSourceReleases(rels, "v1.0.0", false); len(got) != 0 {
		t.Fatalf("stable candidates = %+v, want none", got)
	}
	got := filterSourceReleases(rels, "v1.0.0", true)
	want := []string{"v2.0.0-rc.2", "v2.0.0-rc.1", "v2.0.0-nightly.20261214"}
	if len(got) != len(want) {
		t.Fatalf("prerelease candidates = %+v, want %v", got, want)
	}
	for i, tag := range want {
		if got[i].tag != tag {
			t.Fatalf("candidate[%d] = %s, want %s", i, got[i].tag, tag)
		}
	}
}

func TestMirrorProviderGitLabIgnoresOtherBranches(t *testing.T) {
	withRepoSource(t, sourceGitLab)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.HasSuffix(req.URL.Path, "/repository/compare"):
			if req.URL.Query().Get("from") != updaterBranch {
				t.Fatalf("compare from = %s, want %s", req.URL.Query().Get("from"), updaterBranch)
			}
			to := req.URL.Query().Get("to")
			if to == "v1.2.0" {
				body = `{"commits":[],"compare_same_ref":false}`
			} else {
				body = `{"commits":[{"id":"` + testDevSHA + `"}]}`
			}
		case strings.HasSuffix(req.URL.Path, "/releases"):
			body = `[
				{"tag_name":"v9.0.0","released_at":"2026-11-01T10:00:00Z"},
				{"tag_name":"v8.0.0-beta.1","released_at":"2026-11-01T10:00:00Z"},
				{"tag_name":"v1.2.0","name":"1.2.0","released_at":"2026-11-01T10:00:00Z","assets":{"links":[{"name":"updater-test-darwin-arm64.zip","direct_asset_url":"https://gitlab.com/dtapps/kai/-/releases/v1.2.0/downloads/updater-test-darwin-arm64.zip"},{"name":"SHA256SUMS","direct_asset_url":"https://gitlab.com/dtapps/kai/-/releases/v1.2.0/downloads/SHA256SUMS"}]}}
			]`
		case strings.HasSuffix(req.URL.Path, "/SHA256SUMS"):
			body = strings.Repeat("a", 64) + "  updater-test-darwin-arm64.zip\n"
		default:
			t.Fatalf("unexpected request: %s", req.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	m := &mirrorProvider{
		checkClient:  client,
		client:       client,
		repo:         "dtapps/kai",
		gitlabToken:  "test-token",
		assetMatcher: testAssetMatcher,
		prerelease:   func() bool { return true },
	}
	rel, err := m.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if rel == nil || rel.Version != "1.2.0" || rel.Channel != "stable" {
		t.Fatalf("Release = %+v, want main-only v1.2.0", rel)
	}
}

func TestGiteeReleaseCandidates(t *testing.T) {
	src := &giteeSource{m: &mirrorProvider{}}
	rels := []*sourceRelease{
		src.convert(&giteemodels.Release{TagName: "v1.0.0"}),
		src.convert(&giteemodels.Release{TagName: "v2.0.0-rc.1"}),
		src.convert(&giteemodels.Release{TagName: "v2.0.0-rc.2", Prerelease: true}),
		src.convert(&giteemodels.Release{TagName: "v2.0.0-nightly.20261214"}),
		src.convert(&giteemodels.Release{TagName: "not-semver"}),
		nil,
	}
	if got := filterSourceReleases(rels, "v1.0.0", false); len(got) != 0 {
		t.Fatalf("stable candidates = %+v, want none", got)
	}
	got := filterSourceReleases(rels, "v1.0.0", true)
	want := []string{"v2.0.0-rc.2", "v2.0.0-rc.1", "v2.0.0-nightly.20261214"}
	if len(got) != len(want) {
		t.Fatalf("prerelease candidates = %+v, want %v", got, want)
	}
	for i, tag := range want {
		if got[i].tag != tag {
			t.Fatalf("candidate[%d] = %s, want %s", i, got[i].tag, tag)
		}
	}
}

func TestMirrorProviderGiteeIgnoresOtherBranches(t *testing.T) {
	withRepoSource(t, sourceGitee)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/compare/"):
			if !strings.Contains(req.URL.Path, "/compare/"+updaterBranch+"...") {
				t.Fatalf("compare path = %s, want base %s", req.URL.Path, updaterBranch)
			}
			if strings.HasSuffix(req.URL.Path, "...v1.2.0") {
				body = `{"commits":[]}`
			} else {
				body = `{"commits":[{}]}`
			}
		case strings.HasSuffix(req.URL.Path, "/attach_files"):
			body = `[
				{"id":1,"name":"updater-test-darwin-arm64.zip","size":14,"browser_download_url":"https://gitee.com/dtapps/kai/releases/download/v1.2.0/updater-test-darwin-arm64.zip"},
				{"id":2,"name":"SHA256SUMS","size":70,"browser_download_url":"https://gitee.com/dtapps/kai/releases/download/v1.2.0/SHA256SUMS"}
			]`
		case strings.HasSuffix(req.URL.Path, "/releases"):
			body = `[
				{"id":9,"tag_name":"v9.0.0","created_at":"2026-11-01T10:00:00Z"},
				{"id":8,"tag_name":"v8.0.0-beta.1","prerelease":true,"created_at":"2026-11-01T10:00:00Z"},
				{"id":1,"tag_name":"v1.2.0","name":"1.2.0","created_at":"2026-11-01T10:00:00Z"}
			]`
		case strings.HasSuffix(req.URL.Path, "/SHA256SUMS"):
			body = strings.Repeat("a", 64) + "  updater-test-darwin-arm64.zip\n"
		default:
			t.Fatalf("unexpected request: %s", req.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	m := &mirrorProvider{
		checkClient:  client,
		client:       client,
		repo:         "dtapps/kai",
		giteeToken:   "test-token",
		assetMatcher: testAssetMatcher,
		prerelease:   func() bool { return true },
	}
	rel, err := m.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "1.0.0", Platform: "darwin", Arch: "arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if rel == nil || rel.Version != "1.2.0" || rel.Channel != "stable" {
		t.Fatalf("Release = %+v, want main-only v1.2.0", rel)
	}
}

const (
	testMainSHA = "0123456789abcdef0123456789abcdef01234567"
	testDevSHA  = "89abcdef0123456789abcdef0123456789abcdef"
)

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
		"tag_name":         "v2.0.0",
		"target_commitish": testMainSHA,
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
		"tag_commitish":        testMainSHA,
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

func writeCompare(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":            "ahead",
		"merge_base_commit": map[string]any{"sha": testMainSHA},
		"base_commit":       map[string]any{"sha": testMainSHA},
	})
}
