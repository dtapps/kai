package buildinfo

import (
	"path/filepath"
	"runtime/debug"
	"testing"
)

// setVersion 临时修改 Version 变量（包级可变状态），测试结束自动还原。
func setVersion(t *testing.T, v string) {
	t.Helper()
	old := Version
	Version = v
	t.Cleanup(func() { Version = old })
}

func TestIsDev(t *testing.T) {
	cases := []struct {
		name    string
		version string
		want    bool
	}{
		{"本地默认 0.0.0", "0.0.0", true},
		{"发布版本", "1.2.3", false},
		{"补丁版", "0.0.1", false},
		{"预发布", "0.0.0-rc.1", false},
		{"nightly", "0.0.1-nightly.20260101", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setVersion(t, c.version)
			if got := IsDev(); got != c.want {
				t.Fatalf("IsDev() = %v, want %v (Version=%q)", got, c.want, c.version)
			}
		})
	}
}

func TestDataHome(t *testing.T) {
	setVersion(t, "0.0.0")
	if got := DataHome(); got != ".kai.dev" {
		t.Fatalf("Version=0.0.0 时 DataHome() = %q, want %q", got, ".kai.dev")
	}

	setVersion(t, "1.2.3")
	if got := DataHome(); got != ".kai" {
		t.Fatalf("Version=1.2.3 时 DataHome() = %q, want %q", got, ".kai")
	}
}

func TestDirsAreUnderHome(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "home", "tester")

	t.Run("发布模式", func(t *testing.T) {
		setVersion(t, "1.2.3")
		wantData := filepath.Join(home, ".kai")
		if got := DataDir(home); got != wantData {
			t.Fatalf("DataDir() = %q, want %q", got, wantData)
		}
		if got, want := DBDir(home), filepath.Join(wantData, "data"); got != want {
			t.Fatalf("DBDir() = %q, want %q", got, want)
		}
		if got, want := LogDir(home), filepath.Join(wantData, "logs"); got != want {
			t.Fatalf("LogDir() = %q, want %q", got, want)
		}
	})

	t.Run("开发模式", func(t *testing.T) {
		setVersion(t, "0.0.0")
		wantData := filepath.Join(home, ".kai.dev")
		if got := DataDir(home); got != wantData {
			t.Fatalf("DataDir() = %q, want %q", got, wantData)
		}
		if got, want := DBDir(home), filepath.Join(wantData, "data"); got != want {
			t.Fatalf("DBDir() = %q, want %q", got, want)
		}
		if got, want := LogDir(home), filepath.Join(wantData, "logs"); got != want {
			t.Fatalf("LogDir() = %q, want %q", got, want)
		}
	})
}

// 数据库与日志都必须在数据根目录之下，否则卸载/清理会漏文件。
func TestDBAndLogDirAreUnderDataDir(t *testing.T) {
	setVersion(t, "1.2.3")
	home := t.TempDir()
	data := DataDir(home)

	for name, dir := range map[string]string{"DBDir": DBDir(home), "LogDir": LogDir(home)} {
		rel, err := filepath.Rel(data, dir)
		if err != nil {
			t.Fatalf("%s: filepath.Rel 失败: %v", name, err)
		}
		if rel == ".." || rel == "." {
			t.Fatalf("%s() = %q 不在 DataDir() = %q 之下", name, dir, data)
		}
	}
}

func TestWailsVersion(t *testing.T) {
	cases := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{"nil 构建信息", nil, ""},
		{"无 Wails 依赖", &debug.BuildInfo{Deps: []*debug.Module{{Path: "example.com/other", Version: "v1.0.0"}}}, ""},
		{"直接依赖", &debug.BuildInfo{Deps: []*debug.Module{{Path: "github.com/wailsapp/wails/v3", Version: "v3.2.0"}}}, "v3.2.0"},
		{"本地 replace", &debug.BuildInfo{Deps: []*debug.Module{{Path: "github.com/wailsapp/wails/v3", Version: "v3.0.0", Replace: &debug.Module{Path: "../wails", Version: "v3.3.0"}}}}, "v3.3.0"},
		{"replace 无版本号回退原版本", &debug.BuildInfo{Deps: []*debug.Module{{Path: "github.com/wailsapp/wails/v3", Version: "v3.1.0", Replace: &debug.Module{Path: "../wails"}}}}, "v3.1.0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := wailsVersion(c.info); got != c.want {
				t.Fatalf("wailsVersion() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestGitRevisionPreference(t *testing.T) {
	old := GitCommit
	GitCommit = "abc1234"
	t.Cleanup(func() { GitCommit = old })

	if got := GitRevision(); got != "abc1234" {
		t.Fatalf("GitRevision() = %q, want %q", got, "abc1234")
	}
}

func TestBuildTimestampPreference(t *testing.T) {
	old := BuildTime
	BuildTime = "2026-12-17T12:00:00Z"
	t.Cleanup(func() { BuildTime = old })

	if got := BuildTimestamp(); got != "2026-12-17T12:00:00Z" {
		t.Fatalf("BuildTimestamp() = %q, want %q", got, "2026-12-17T12:00:00Z")
	}
}

func TestGoVersionNonEmpty(t *testing.T) {
	if GoVersion() == "" {
		t.Fatal("GoVersion() 为空")
	}
}
