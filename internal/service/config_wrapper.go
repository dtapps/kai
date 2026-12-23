package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/updater"

	"cnb.cool/dtapp/kai/internal/buildinfo"
	"cnb.cool/dtapp/kai/internal/events"
	"cnb.cool/dtapp/kai/internal/hotkey"
	"cnb.cool/dtapp/kai/internal/httplogstore"
	"cnb.cool/dtapp/kai/internal/i18n"
	"cnb.cool/dtapp/kai/internal/model"
	"cnb.cool/dtapp/kai/internal/settings"
)

const (
	// githubReleasePage GitHub 构建对应的发布页。
	githubReleasePage = "https://github.com/dtapps/kai/releases"
	// cnbReleasePage CNB 构建对应的发布页。
	cnbReleasePage = "https://cnb.cool/dtapp/kai/-/releases"
	// gitlabReleasePage GitLab 构建对应的发布页。
	gitlabReleasePage = "https://gitlab.com/dtapps/kai/-/releases"
	// giteeReleasePage Gitee 构建对应的发布页。
	giteeReleasePage = "https://gitee.com/dtapps/kai/releases"
)

// ConfigWrapper 负责 UI 配置（语言/主题/默认引擎/热键/TTS/执行键）的持久化与读取，
// 以及语言/主题的解析与对外查询。引擎配置（Engines）由 EngineWrapper 独立管理。
// 仅暴露 RPC，不实现 wails 生命周期三件套。
type ConfigWrapper struct {
	settingsSvc *settings.Service
	app         *application.App
	hotkeyMgr   *hotkey.Manager
	// updaterChanged 更新相关开关（预发布/自动更新/自动重启）变化后的回调，
	// 用于让托盘菜单等外部 UI 同步（托盘复选框状态、重启入口等）。
	updaterChanged func()
	// autostartChanged 开机自启开关变化后的回调，用于重建托盘菜单的勾选状态。
	autostartChanged func()
}

// NewConfigWrapper 构造配置 Wrapper。app 与 hotkeyMgr 允许在启动编排后注入。
func NewConfigWrapper(st *settings.Service, app *application.App, hm *hotkey.Manager) *ConfigWrapper {
	return &ConfigWrapper{settingsSvc: st, app: app, hotkeyMgr: hm}
}

// SetApp 在 app 就绪后注入。
func (w *ConfigWrapper) SetApp(app *application.App) {
	w.app = app
}

// SetUpdaterChangedHook 注册「更新开关变化」回调（托盘注册后由 main 注入）。
func (w *ConfigWrapper) SetUpdaterChangedHook(fn func()) {
	w.updaterChanged = fn
}

// SetAutoStartChangedHook 注册「开机自启开关变化」回调（托盘注册后由 main 注入）。
func (w *ConfigWrapper) SetAutoStartChangedHook(fn func()) {
	w.autostartChanged = fn
}

// GetAutoStart 返回当前开机自启状态。
// 状态由 Wails 跨平台 Autostart 管理（不写入 settings.json），与托盘菜单共用同一来源；
// macOS 上 SMAppService 失败时还会检查 LaunchAgent 回退 plist。
func (w *ConfigWrapper) GetAutoStart() bool {
	if w.app == nil {
		return false
	}
	enabled, err := IsAutoStartEnabled(w.app)
	if err != nil {
		slog.Warn(i18n.T("log.autostart_status_failed"), slog.String("error", err.Error()))
	}
	return enabled
}

// SetAutoStart 启用/关闭开机自启，并通知托盘菜单刷新勾选状态。
func (w *ConfigWrapper) SetAutoStart(enabled bool) error {
	if w.app == nil {
		return errors.New("autostart: app not ready")
	}
	var err error
	if enabled {
		err = EnableAutoStart(w.app)
	} else {
		err = DisableAutoStart(w.app)
	}
	if err != nil {
		return err
	}
	if w.autostartChanged != nil {
		w.autostartChanged()
	}
	return nil
}

// Theme 返回用户配置的主题（auto/light/dark，未配置回退 auto）。
func (w *ConfigWrapper) Theme() string {
	if w.settingsSvc.Get() == nil {
		return string(model.ThemeAuto)
	}
	return w.settingsSvc.Get().Theme
}

// GetTheme 返回当前主题配置（可能含 auto）。
func (w *ConfigWrapper) GetTheme() string {
	if w.settingsSvc.Get() == nil || w.settingsSvc.Get().Theme == "" {
		return string(model.ThemeAuto)
	}
	return w.settingsSvc.Get().Theme
}

// GetSystemTheme 返回当前系统外观解析后的实际主题（dark/light）。
// Wails webview 内的 matchMedia('prefers-color-scheme') 在 macOS 上可能不可靠，
// 因此由后端通过 application.Env.IsDarkMode() 提供唯一可信来源。
func (w *ConfigWrapper) GetSystemTheme() string {
	if w.app != nil && w.app.Env.IsDarkMode() {
		return string(model.ThemeDark)
	}
	return string(model.ThemeLight)
}

// SetTheme 持久化主题配置。
func (w *ConfigWrapper) SetTheme(theme string) error {
	cfg := w.settingsSvc.Get()
	if cfg == nil {
		return nil
	}
	cfg.Theme = theme
	if err := w.settingsSvc.Save(); err != nil {
		return err
	}
	if w.app != nil {
		w.app.Event.Emit(events.EventThemeChanged, events.ThemeChangedPayload{
			Mode:  cfg.Theme,
			Theme: w.GetSystemTheme(),
		})
	}
	return nil
}

// SaveConfig 持久化 UI 配置到 settings.json；语言/主题变更会全局同步。
func (w *ConfigWrapper) SaveConfig(cfg *settings.Settings) error {
	cur := w.settingsSvc.Get()
	if cur == nil {
		return nil
	}
	langChanged := cur.Language != cfg.Language
	themeChanged := cur.Theme != cfg.Theme
	httpLogRetentionChanged := cur.HttpLog.RetentionDays != cfg.HttpLog.RetentionDays
	updaterChanged := cur.Updater != cfg.Updater
	dockIconChanged := cur.ShowDockIcon != cfg.ShowDockIcon
	cur.Language = cfg.Language
	cur.Theme = cfg.Theme
	cur.DefaultTo = cfg.DefaultTo
	cur.DefaultFrom = cfg.DefaultFrom
	cur.Hotkeys = cfg.Hotkeys
	cur.TTS = cfg.TTS
	cur.ExecKeys = cfg.ExecKeys
	cur.AutoClipboard = cfg.AutoClipboard
	cur.CopyKeySnapshot = cfg.CopyKeySnapshot
	cur.AnalyticsEnabled = cfg.AnalyticsEnabled
	// 静默启动：只在启动时决定是否隐藏主窗口，保存即写入配置、下次启动生效。
	cur.SilentStart = cfg.SilentStart
	// 程序坞图标：macOS 上运行时立即切换激活策略，无需重启。
	cur.ShowDockIcon = cfg.ShowDockIcon
	// 更新器开关：预发布通道 / 自动更新 / 更新完自动重启。
	// 预发布每次检测时实时读取，自动更新由后台调度循环每轮读取，均无需重启即生效。
	cur.Updater = cfg.Updater
	// 前端只维护保留天数；http_log.enabled 仍由 settings.json 控制，避免误关日志。
	cur.HttpLog.RetentionDays = cfg.HttpLog.RetentionDays
	if err := w.settingsSvc.Save(); err != nil {
		return err
	}
	// httplog 保留天数变更后立即按新策略清理一次，并同步给定时清理 goroutine。
	if httpLogRetentionChanged {
		httplogstore.SetRetentionDays(cur.HttpLog.RetentionDays)
	}
	// 热键配置同步后直接重注册，保证保存即生效
	if w.hotkeyMgr != nil {
		w.hotkeyMgr.Register()
	}
	// 更新开关变化：让托盘菜单等外部 UI 同步（托盘复选框状态随设置中心变化）。
	if updaterChanged && w.updaterChanged != nil {
		w.updaterChanged()
	}
	// 程序坞图标开关变化：立即切换 macOS 激活策略（Dock 图标显示/隐藏）。
	if dockIconChanged && w.app != nil {
		ApplyDockIcon(cur.ShowDockIcon)
	}
	// 定时检查间隔改为 0：立即停掉框架已启动的周期轮询（框架不支持运行时重新启动，
	// 从 0 改回正数需重启应用生效，设置页已有提示）。
	if updaterChanged && cur.Updater.CheckIntervalHours <= 0 && w.app != nil {
		go w.app.Updater.StopPeriodicCheck()
	}
	if langChanged {
		i18n.SetLocale(cur.Language)
	}
	if w.app != nil {
		if langChanged {
			w.app.Event.Emit(events.EventLocaleChanged, events.LocaleChangedPayload{
				Mode:     cur.Language,
				Language: i18n.ResolveLocale(cur.Language),
			})
		}
		if themeChanged {
			w.app.Event.Emit(events.EventThemeChanged, events.ThemeChangedPayload{
				Mode:  cur.Theme,
				Theme: w.GetSystemTheme(),
			})
		}
	}
	return nil
}

// NamedItem 带展示名的条目（供前端下拉/列表使用）。
type NamedItem struct {
	Value string `json:"value"` // 选项值（标识）
	Name  string `json:"name"`  // 选项展示名
}

// GetLanguages 返回支持的语言 (value=code, name=展示名)。
func (w *ConfigWrapper) GetLanguages(lang string) []NamedItem {
	codes := model.AllLanguages()
	items := make([]NamedItem, 0, len(codes))
	for _, c := range codes {
		items = append(items, NamedItem{Value: string(c), Name: string(c)})
	}
	return items
}

// GetConfig 返回当前配置指针。
func (w *ConfigWrapper) GetConfig() *settings.Settings {
	return w.settingsSvc.Get()
}

// CheckUpdate 手动检查更新并安装（设置页「检查更新」按钮，与托盘流程一致）。
// 返回空串表示检查/安装流程正常完成（已是最新或更新已就绪）；非空为错误信息，
// 由前端弹出对话框展示。
func (w *ConfigWrapper) CheckUpdate() (errMsg string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error(i18n.T("log.check_update_panic"), "panic", r)
			errMsg = fmt.Sprintf("%s: %v", i18n.T("log.check_update_panic"), r)
		}
	}()
	if w.app == nil || w.app.Updater == nil || w.app.Updater.State() == updater.StateUnconfigured {
		return i18n.T("log.updater_not_configured")
	}
	if err := w.app.Updater.CheckAndInstall(context.Background()); err != nil {
		slog.Warn(i18n.T("log.check_update_failed"), "error", err)
		return err.Error()
	}
	return ""
}

// OpenReleasePage 打开当前构建发布来源（GitHub / CNB）对应的发布页。
func (w *ConfigWrapper) OpenReleasePage() error {
	if w.app == nil {
		return errors.New("app not ready")
	}
	page := githubReleasePage
	if buildinfo.IsGitee() {
		page = giteeReleasePage
	} else if buildinfo.IsGitLab() {
		page = gitlabReleasePage
	} else if buildinfo.IsCNB() {
		page = cnbReleasePage
	}
	return w.app.Browser.OpenURL(page)
}
