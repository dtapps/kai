package main

import (
	"context"
	"embed"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"time"

	"cnb.cool/dtapp/kai/internal/analytics"
	"cnb.cool/dtapp/kai/internal/buildinfo"
	"cnb.cool/dtapp/kai/internal/configstore"
	"cnb.cool/dtapp/kai/internal/engine"
	kevents "cnb.cool/dtapp/kai/internal/events"
	"cnb.cool/dtapp/kai/internal/execkey"
	"cnb.cool/dtapp/kai/internal/historystore"
	"cnb.cool/dtapp/kai/internal/hotkey"
	"cnb.cool/dtapp/kai/internal/httplogstore"
	"cnb.cool/dtapp/kai/internal/i18n"
	"cnb.cool/dtapp/kai/internal/logutil"
	"cnb.cool/dtapp/kai/internal/model"
	"cnb.cool/dtapp/kai/internal/network"
	"cnb.cool/dtapp/kai/internal/selection"
	"cnb.cool/dtapp/kai/internal/service"
	serviceupdater "cnb.cool/dtapp/kai/internal/service/updater"
	"cnb.cool/dtapp/kai/internal/settings"
	"cnb.cool/dtapp/kai/internal/translate"
	"cnb.cool/dtapp/kai/internal/webview"
	"cnb.cool/dtapp/kai/pkg/swiftbridge"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed assets/trayicon.png
var trayIcon []byte

func init() {
	// 注册自定义事件类型，供后端 emit / 前端监听。
	// 必须 emit 的数据类型与注册类型严格一致，否则 Wails3 validateCustomEvent 会 panic。
	application.RegisterEvent[kevents.LocaleChangedPayload](kevents.EventLocaleChanged)
	application.RegisterEvent[kevents.ThemeChangedPayload](kevents.EventThemeChanged)
	application.RegisterEvent[string](kevents.EventWindowShow)
	application.RegisterEvent[string](kevents.EventWindowClosing)
	application.RegisterEvent[string](kevents.EventSettingsTab)
	application.RegisterEvent[bool](kevents.EventAutoClipboardChanged)
	application.RegisterEvent[[]string](kevents.EventHotkeysChanged)
	application.RegisterEvent[string](kevents.EventInputFill)
	application.RegisterEvent[model.TranslateResult](kevents.EventTranslateResult)
	application.RegisterEvent[model.ScreenshotResult](kevents.EventScreenshotOCR)
	application.RegisterEvent[struct{}](kevents.EventWindowScreenshot)
	application.RegisterEvent[struct{}](kevents.EventScreenshotRecapture)
	application.RegisterEvent[kevents.ScreenshotRetranslatePayload](kevents.EventScreenshotRetranslate)
}

// activationPolicyForDock 根据「显示程序坞图标」设置决定启动激活策略：
// 开启用 Regular（有 Dock 图标与菜单栏），关闭用 Accessory（仅状态栏托盘）。
func activationPolicyForDock(showDockIcon bool) application.ActivationPolicy {
	if showDockIcon {
		return application.ActivationPolicyRegular
	}
	return application.ActivationPolicyAccessory
}

// displayVersion 返回界面展示用的版本号：CI 注入的纯数字版本（如 1.2.3）加上
// v 前缀，与发布 tag（v1.2.3）及更新窗口的显示口径对齐；非数字版本（如本地
// dev 构建的 "dev"）原样返回，避免出现 "Kai vdev"。
// 注意：仅用于展示；updater.CurrentVersion / 日志 / 统计上报仍用原始值。
func displayVersion() string {
	v := buildinfo.Version
	if v == "" || v[0] < '0' || v[0] > '9' {
		return v
	}
	return "v" + v
}

// resolveIsDark 把 settings 里的主题（可能含 auto）解析为「是否深色」。
// auto 用系统真实外观（IsDarkMode）决定；非 auto 按取值判断。
func resolveIsDark(theme string, app *application.App) bool {
	if theme == string(model.ThemeAuto) || theme == "" {
		return app != nil && app.Env.IsDarkMode()
	}
	return theme == string(model.ThemeDark)
}

func applyWindowTheme(theme string) {
	mode := model.Theme(theme)
	setWindowTheme(settingsWindow, mode)
	setWindowTheme(translateWindow, mode)
	setWindowTheme(screenshotWindow, mode)
}

func main() {
	// ── 阶段一：创建数据目录（最早执行，此时尚不知用户语言，失败文案直接写中文）──
	// 开发构建（buildinfo.IsDev() 为 true，即 `wails3 dev` / 未注入 VERSION）使用独立的
	// .kai.dev 目录，与正式版 .kai 隔离，避免开发调试污染正式数据。
	homeDir, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("获取用户主目录失败: %v", err)
	}
	dataDir := buildinfo.DataDir(homeDir)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}
	// 数据库文件（config.db / history.db / httplog.db）统一放在 DataDir 的 data/ 子目录下，
	// 即 ~/.kai/data/（或 dev 的 ~/.kai.dev/data/）。目录规则由 buildinfo.DBDir 提供。
	dbDir := buildinfo.DBDir(homeDir)
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		log.Fatalf("创建数据库目录失败: %v", err)
	}

	// ── 阶段一·五：动态加载 Swift 桥接层（purego 运行时 Dlopen）──
	// 必须在任何 kai_* 调用（SetLogConfig/SetBridgeLocale/OCR/Translate 等）之前完成。
	// Init("") 默认加载与本源文件同目录的 libkai_bridge.dylib（开发态位于
	// pkg/swiftbridge/）；打包进 app bundle 时由 build 脚本拷入并传绝对路径。
	// 加载失败不致命（仅记录），缺失符号的函数变量保持 nil，调用时在对应包内报错，
	// 保证非 macOS 或 dylib 缺失环境仍能编译/启动其余功能。
	if err := swiftbridge.Init(""); err != nil {
		log.Printf("WARN: Swift 桥接层动态加载失败（部分 macOS 专属功能不可用）: %v", err)
	}

	// ── 阶段二：获取设置（日志/i18n 依赖它，必须在数据库初始化之前）──
	settingsService, err := settings.NewService(dataDir)
	if err != nil {
		log.Fatalf("加载设置失败: %v", err)
	}
	if err := settingsService.Save(); err != nil {
		log.Fatalf("写回设置失败: %v", err)
	}
	// 初始化匿名统计（加载设备 ID；是否实际上报由开关 + 构建模式在 Track 时判定）。
	analytics.Init(dataDir, settingsService)
	logCfg := settingsService.Get().Log

	// app 提升为函数级变量，使前置注册的 OnChange 闭包（早于 application.New）可引用。
	var app *application.App

	// 主日志：按天滚动写 dataDir/logs/kai.log（可随时 tail -f 查看），
	// 等级/保留天数/压缩全部取自 settings.json 的 log 段，不写死。
	logRotator := initLogging(homeDir, logCfg)

	// 全局兜底：捕获主流程及任何 goroutine 中未 recover 的 panic，
	// 先写 ERROR 日志（确保在 Close 落盘前写入）再关闭日志文件退出，
	// 避免进程静默消失、无任何痕迹。必须在 initLogging 之后注册。
	defer func() {
		if r := recover(); r != nil {
			slog.Error(i18n.T("log.global_panic"), "panic", r)
			slog.Error(i18n.T("log.global_panic_stack"), "stack", string(debug.Stack()))
			_ = logRotator.Close()
		}
	}()
	slog.Info(i18n.T("log.app_starting", "Version", buildinfo.Version, "GitCommit", buildinfo.GitCommit))
	slog.Info(i18n.T("log.data_dir", "Dir", dataDir))

	// 前端日志独立落盘到 dataDir/logs/frontend.log（前端 console / JS 错误经此转发）。
	// 初始等级/保留天数/压缩同样取自 settings.json 的 log 段；后续由 applyLogConfig 实时同步。
	frontendLogFW, err := logutil.NewFrontendWriter(buildinfo.LogDir(homeDir), logutil.ParseLevel(logCfg.Level), logCfg.RetentionDays, logCfg.Compress)
	if err != nil {
		log.Printf(i18n.T("log.frontend_log_init_failed"), err)
	}
	frontendLogSvc := logutil.NewFrontendLogService(frontendLogFW)

	// ── 阶段三：数据库初始化（必须在阶段二「获取设置」之后，日志/i18n 已就绪）──
	// 初始化 HTTP 请求日志存储：必须在引擎注册（BuildHTTPClient→WrapTransport）
	// 之前点火，否则 httplog 未启用、日志层不被包裹，翻译请求不会入库。
	httpLogCfg := settingsService.Get().HttpLog
	slog.Info(i18n.T("log.http_log_status"), "enabled", httpLogCfg.Enabled, "retention_days", httpLogCfg.RetentionDays, "dbDir", dbDir)
	if err := httplogstore.Init(dbDir, httpLogCfg.Enabled); err != nil {
		slog.Warn(i18n.T("log.http_log_init_failed"), "error", err)
	} else {
		slog.Info(i18n.T("log.http_log_initialized"), "enabled", httpLogCfg.Enabled, "db", dbDir+"/httplog.db")
	}
	// 启动过期日志定时清理：仅在 enabled 时 Init 已就绪 connDSN，
	// retention_days<=0 时 StartCleanup 内部直接 return，安全。
	httplogstore.StartCleanup(httpLogCfg.RetentionDays, slog.Default())

	i18n.SetLocale(settingsService.Get().Language)

	// 运行时语言切换：外部/热重载改 settings.json 时，OnChange 同步后端 i18n 语言环境，
	// 使后端返回的错误/日志文案跟随界面语言变化（与 SaveConfig 内的主动同步互补）。
	// 同时同步日志等级 / 清理策略（log 段）。
	settingsService.OnChange(func(cfg *settings.Settings) {
		i18n.SetLocale(cfg.Language)
		applyLogConfig(logRotator, frontendLogSvc, cfg.Log, homeDir)
		// 外部修改 settings.json 的 http_log.retention_days 时同步清理策略
		// （设置页保存走 ConfigWrapper.SaveConfig，已直接调用 SetRetentionDays）。
		httplogstore.SetRetentionDays(cfg.HttpLog.RetentionDays)
	})

	// 启动即应用一次日志配置（等级/清理策略/压缩可被 settings.json 的 log 段覆盖），
	// 同时把同一套 LogConfig 同步给 Swift 桥接层，使 kai-bridge.log 与 kai.log 一致。
	applyLogConfig(logRotator, frontendLogSvc, settingsService.Get().Log, homeDir)

	// 领域包与薄 Wrapper 的显式依赖注入（取代旧 ServiceContext 大容器）。
	// 构造时 app 尚未创建，先传 nil 占位，待 application.New 之后由 AppService.SetApp 统一注入。
	reg := engine.NewRegistry()
	// 历史库 / 引擎配置库（阶段三：数据库）
	histDB, err := historystore.Open(filepath.Join(dbDir, "history.db"))
	if err != nil {
		log.Fatalf(i18n.T("log.open_history_db_failed"), err)
	}
	cfgDB, err := configstore.Open(filepath.Join(dbDir, "config.db"))
	if err != nil {
		log.Fatalf(i18n.T("log.open_config_db_failed"), err)
	}

	trSvc := translate.NewService(reg, histDB, settingsService, nil)
	trSvc.SetConfigStore(cfgDB)
	selSvc := selection.NewService(nil, settingsService)

	// 顶层服务引用（闭包延迟解析，运行时已赋值）
	var appSvc *service.AppService
	var windowSvc *service.WindowWrapper
	// 通知服务：封装授权检查与安全发送，复用 Wails 已注册的单例。
	var notifySvc *service.NotificationService

	// 执行键：复制键触发后把选区回填主窗口
	ekCtrl := execkey.NewExecKeyController(settingsService, nil, selSvc)

	// 快捷键管理器：回调闭包桥接到 domain service
	hm := hotkey.NewManager(nil, settingsService, ekCtrl,
		func() application.Window { return translateWindow },
		func() error { _, err := trSvc.ScreenshotOCR(reg.DefaultOCREngineName()); return err },
		func() error {
			_, err := trSvc.ScreenshotTranslate(kevents.ScreenshotSessionScreenshot)
			return err
		},
		func() application.Window { return screenshotWindow },
		func(active []string) {
			if appSvc != nil {
				appSvc.EmitHotkeysChanged(active)
			}
		},
	)

	windowSvc = service.NewWindowWrapper(nil)
	configSvc := service.NewConfigWrapper(settingsService, nil, hm)
	engineSvc := service.NewEngineWrapper(reg, cfgDB, settingsService, nil, hm)
	historySvc := service.NewHistoryWrapper(histDB, cfgDB)
	translateSvc := service.NewTranslateWrapper(trSvc)
	appSvc = service.NewAppService(settingsService, trSvc, ekCtrl, hm, reg, histDB, cfgDB, nil)
	// 必须先初始化 wails notifications 单例（notifications.New 才会给 NotificationService_ 赋值），
	// 否则它是 nil 指针，传给 application.NewService 后 wails 在反射绑定方法时
	// 会对 nil 指针调 reflect.Value.Type → panic "reflect.Value.Type on zero Value"。
	notifications.New()
	notifySvc = service.NewNotificationService(notifications.NotificationService_)

	appOpts := application.Options{
		Name:        buildinfo.AppName,
		Description: i18n.T("app.description"),
		Services: []application.Service{
			// 核心服务（翻译/OCR/辅助功能/生命周期），集中编排启动
			application.NewService(appSvc),
			// 领域薄 Wrapper（前端按领域调用）
			application.NewService(configSvc),
			application.NewService(engineSvc),
			application.NewService(historySvc),
			application.NewService(translateSvc),
			application.NewService(windowSvc),
			// 前端日志桥接：接收前端 console / JS 错误，写入 logs/frontend.log
			application.NewService(frontendLogSvc),
			// 原生桌面通知（封装授权检查的 NotificationService wrapper，macOS 走 UNUserNotificationCenter，
			// 不再经前端 Web Notification 转发）
			application.NewService(notifySvc),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			// Accessory：agent app，启动即无 Dock 图标、无菜单栏，只在状态栏托盘；
			// 若设置里开启了程序坞图标则用 Regular，启动即显示 Dock 图标。
			// 由 Wails 在 Cocoa 初始化阶段设置，比运行时切换更早，无闪烁。
			ActivationPolicy: activationPolicyForDock(settingsService.Get().ShowDockIcon),
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		// 单实例：Wails v3 内置（macOS 用 flock + NSDistributedNotification 通知首个实例）。
		// 第二次启动时第二个进程会触发 OnSecondInstanceLaunch 并把自身退出，
		// 由首个实例把主窗口唤到前台，避免多实例争抢数据库/快捷键/托盘。
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "cnb.cool.dtapp.kai",
			OnSecondInstanceLaunch: func(data application.SecondInstanceData) {
				slog.Info(i18n.T("log.single_instance_second_launch"))
				// Kai 是 Accessory app（无主窗口常驻，仅托盘），第二次启动时把
				// 已有实例的设置窗口唤到前台（与托盘菜单行为一致）。主线程安全地走 Show/Focus。
				service.ShowSettingsWindow(app)
			},
		},
	}
	// Windows 专属：注入 WebView2 浏览器参数（GPU 兜底，规避偶发 80010108）。
	// AdditionalBrowserArgs 是 application.Options 的 Windows 专属字段，故由
	// webview.ApplyOptions 按平台设置（非 Windows 为空操作）。
	webview.ApplyOptions(&appOpts)
	app = application.New(appOpts)
	appSvc.SetApp(app) // 统一注入 app 到 AppService 内部持有的 domain 与 Wrapper
	// main.go 侧直接 Bind 的 wrapper 实例（与 AppService 内部不是同一批），
	// 同样需要 app 才能执行 Event.Emit 广播，故在此逐一注入。
	ekCtrl.SetApp(app) // 传导 app 到 execKeyCtrl 及其持有的 selection.Service（剪贴板读取依赖）
	configSvc.SetApp(app)
	engineSvc.SetApp(app)
	windowSvc.SetApp(app)
	trSvc.SetApp(app) // 传导 app 到 translate.Service，截图 OCR/翻译结果依赖 Event.Emit 广播给前端

	// 前端通过 runtime.EventsEmit('kai:window:show', 'settings'|'translate') 呼出窗口
	app.Event.On(kevents.EventWindowShow, func(e *application.CustomEvent) {
		name, _ := e.Data.(string)
		switch name {
		case "translate":
			windowSvc.ShowTranslateWindow()
		case "settings":
			windowSvc.ShowSettings()
		case "screenshot":
			showScreenshotWindow()
		}
	})

	// 前端「重新截图」按钮：隐藏窗口后重新走一次区域截图→OCR→翻译流程。
	app.Event.On(kevents.EventScreenshotRecapture, func(e *application.CustomEvent) {
		if screenshotWindow != nil {
			screenshotWindow.Hide()
		}
		go func() {
			if _, err := trSvc.ScreenshotTranslate(kevents.ScreenshotSessionScreenshot); err != nil {
				slog.Error(i18n.T("log.screenshot_retake_failed"), slog.Any("error", err))
			}
		}()
	})

	// 前端改语言后触发：复用最近一次 OCR 原文，跳过截图/OCR 直接用新语言重新翻译并增量推送。
	app.Event.On(kevents.EventScreenshotRetranslate, func(e *application.CustomEvent) {
		p, ok := e.Data.(kevents.ScreenshotRetranslatePayload)
		if !ok {
			slog.Error(i18n.T("log.screenshot_retranslate_failed"), slog.String("reason", "invalid payload"))
			return
		}
		go func() {
			if err := trSvc.ScreenshotRetranslate(p.Session, p.From, p.To); err != nil {
				slog.Error(i18n.T("log.screenshot_retranslate_failed"), slog.Any("error", err))
			}
		}()
	})

	// 窗口初始外观：
	// - macOS：auto 用 DefaultAppearance（不设显式外观，由 AppKit 跟随系统，避免
	//   系统主题变更通知与 AppleInterfaceStyle 更新时序差导致标题栏颜色错位）；
	//   light/dark 用固定外观。
	// - Windows：auto 仍按当前系统外观落一个初值，后续由我们的主题事件按注册表
	//   实时更新（若用 SystemDefault，Wails 会常驻监听系统主题，用户再手动选
	//   light/dark 后会被系统值覆盖）。
	themeMode := model.Theme(settingsService.Get().Theme)
	startupDark := resolveIsDark(settingsService.Get().Theme, app)
	macAppearance := application.DefaultAppearance
	winTheme := application.Light
	switch themeMode {
	case model.ThemeLight:
		macAppearance = application.NSAppearanceNameAqua
	case model.ThemeDark:
		macAppearance = application.NSAppearanceNameDarkAqua
		winTheme = application.Dark
	default:
		if startupDark {
			winTheme = application.Dark
		}
	}

	// 主窗口（设置页作为主界面，启动即显示）
	settingsWindow = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:   model.WindowSettings,
		Title:  i18n.T("window.settings_title"),
		Width:  1280,
		Height: 800,
		URL:    "/settings.html",
		Mac: application.MacWindow{
			Appearance: macAppearance,
		},
		Windows: application.WindowsWindow{
			HiddenOnTaskbar: false,
			Theme:           winTheme,
		},
		// 标题栏 最小化/最大化/关闭按钮
		MinimiseButtonState: application.ButtonHidden,
		MaximiseButtonState: application.ButtonHidden,
		CloseButtonState:    application.ButtonEnabled,
	})
	_ = settingsWindow.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		event.Cancel()
		settingsWindow.Hide()
	})
	// 主窗口启动居中；静默开启时创建后立即隐藏，只留托盘常驻。
	// 不用 Hidden:true 创建（Windows WebView2 竞态，见 ADR-0004），创建后 Hide() 更安全。
	settingsWindow.Center()
	if settingsService.Get().SilentStart {
		settingsWindow.Hide()
	}

	// 输入翻译窗口
	translateWindow = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:      model.WindowTranslate,
		Title:     i18n.T("window.translate_title"),
		Width:     420,
		Height:    560,
		MinWidth:  420,
		MaxWidth:  420,
		MinHeight: 520,
		URL:       "/translate.html",
		Mac: application.MacWindow{
			Appearance: macAppearance,
		},
		Windows: application.WindowsWindow{
			HiddenOnTaskbar: false,
			Theme:           winTheme,
		},
		// 标题栏 最小化/最大化/关闭按钮
		MinimiseButtonState: application.ButtonEnabled,
		MaximiseButtonState: application.ButtonHidden,
		CloseButtonState:    application.ButtonEnabled,
	})
	// 禁用 Hidden:true 创建，改为创建后即 Hide()，避免 Windows 上
	// WebView2 controller 延迟创建引发的 80010108 COM 竞态崩溃。
	translateWindow.Hide()
	// 点红 X = 隐藏窗口（不退出）：用 RegisterHook 在 WindowClosing 的
	// 销毁 listener 之前 Cancel 掉关闭，并改为 Hide。这样红 X 保留、
	// 窗口不被销毁，随时可再次 Show。
	_ = translateWindow.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		event.Cancel()
		// 红 X = 隐藏窗口（不退出）：先广播 kai:window:closing 让前端清空翻译输入/结果，
		// 再 Hide。窗口不销毁（Svelte 组件仍挂载），下次唤出时是干净状态。
		if app != nil {
			app.Event.Emit(kevents.EventWindowClosing, model.WindowTranslate)
		}
		translateWindow.Hide()
	})
	translateWindow.Center()

	// 截图翻译窗口：左图右译。由截图快捷键/EventScreenshotOCR 呼出。
	screenshotWindow = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:      model.WindowScreenshot,
		Title:     i18n.T("window.screenshot_title"),
		Width:     900,
		Height:    600,
		MinWidth:  600,
		MinHeight: 400,
		URL:       "/screenshot.html",
		Mac: application.MacWindow{
			Appearance: macAppearance,
		},
		Windows: application.WindowsWindow{
			HiddenOnTaskbar: false,
			Theme:           winTheme,
		},
		// 标题栏 最小化/最大化/关闭按钮
		MinimiseButtonState: application.ButtonEnabled,
		MaximiseButtonState: application.ButtonHidden,
		CloseButtonState:    application.ButtonEnabled,
	})
	// 创建即 Hide：完成真实初始化（建 impl + 加载 WebView + 设 Shadow/AlwaysOnTop）后隐藏，
	// 等效于预建。之后截图路径 Show() 走轻量 orderFront，不再卡 Hidden 状态机。
	screenshotWindow.Hide()
	_ = screenshotWindow.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		event.Cancel()
		// 红 X = 隐藏窗口（不退出）：先广播 kai:window:closing 让前端清空截图与译文，
		// 再 Hide。窗口不销毁（Svelte 组件仍挂载），下次唤出时是干净状态。
		if app != nil {
			app.Event.Emit(kevents.EventWindowClosing, model.WindowScreenshot)
		}
		screenshotWindow.Hide()
	})
	app.Event.On(kevents.EventThemeChanged, func(e *application.CustomEvent) {
		if payload, ok := e.Data.(kevents.ThemeChangedPayload); ok {
			applyWindowTheme(payload.Mode)
		}
	})
	registerTray(app, hm, configSvc, settingsService)
	registerAppMenu(app, hm, configSvc, settingsService)
	// 设置中心保存更新开关后重建托盘菜单，保证托盘复选框与设置页显示一致。
	configSvc.SetUpdaterChangedHook(func() {
		rebuildTrayMenu(app, hm, configSvc, settingsService)
	})
	// 设置中心切换开机自启后重建托盘菜单，保证托盘复选框与设置页显示一致。
	configSvc.SetAutoStartChangedHook(func() {
		rebuildTrayMenu(app, hm, configSvc, settingsService)
	})

	// 语言变更后，用最新语言重建托盘菜单文案（托盘为原生，只能后端重建）。
	// 优先用事件 payload 携带的语言（mode 可能含 auto，由 i18n 解析为具体语言），
	// 避免依赖配置落盘时序导致菜单仍显示旧语言。
	app.Event.On(kevents.EventLocaleChanged, func(e *application.CustomEvent) {
		if e != nil && e.Data != nil {
			if p, ok := e.Data.(kevents.LocaleChangedPayload); ok {
				if p.Mode != "" {
					i18n.SetLocale(p.Mode)
				} else if p.Language != "" {
					i18n.SetLocale(p.Language)
				}
				// 同步当前界面语言给 Swift 桥接层，使 kai-bridge.log 调试日志跟随切换。
				engine.SetBridgeLocale(i18n.GetLocale())
			}
		}
		rebuildTrayMenu(app, hm, configSvc, settingsService)
	})

	// 快捷键启用状态变更（保存后重注册完成会广播）后，重建托盘菜单动态显示对应项。
	app.Event.On(kevents.EventHotkeysChanged, func(e *application.CustomEvent) {
		rebuildTrayMenu(app, hm, configSvc, settingsService)
	})

	// 配置自更新功能
	updaterCheckClient := network.BuildHTTPClient(*settingsService.Get())
	updaterDownloadClient := network.BuildHTTPClient(*settingsService.Get())
	updaterDownloadClient.Timeout = 0
	gh, err := serviceupdater.New(updaterCheckClient, updaterDownloadClient,
		// 预发布通道实时读取设置：保存后下一次检测即生效，无需重启。
		func() bool { return settingsService.Get().Updater.Prerelease })
	if err != nil {
		slog.Error(i18n.T("log.updater_init_failed"), "error", err)
	} else if err := app.Updater.Init(updater.Config{
		CurrentVersion: buildinfo.Version,
		Providers:      []updater.Provider{gh},
		// 定时自动检查更新：交给 updater 框架的 periodicCheckLoop。
		// 0 表示关闭（Config.CheckInterval == 0 时 Init 不启动轮询）。
		CheckInterval: updaterCheckInterval(settingsService.Get().Updater.CheckIntervalHours),
		// 使用框架内置更新窗口（默认模板），只覆盖标题与尺寸等 chrome。
		Window: &updater.BuiltinWindow{
			Options: updater.WindowOptions{
				Title: i18n.T("updater.title"),
			},
		},
	}); err != nil {
		slog.Error(i18n.T("log.updater_init_failed"), "error", err)
	} else {
		// 更新就绪（已下载、校验完成，等待替换二进制）。
		// 是否自动重启由设置项 updater.auto_restart 决定：
		//   - 开启：稍等日志落盘后走 updater 的 helper 替换流程并退出进程；
		//   - 关闭：保留「已就绪」状态，发桌面通知，并在托盘菜单提供手动重启入口。
		app.Event.On(updater.EventUpdateReady, func(e *application.CustomEvent) {
			slog.Info(i18n.T("log.updater_ready"))
			// 重建托盘菜单，使「重启并安装更新」入口随 ready 状态出现。
			rebuildTrayMenu(app, hm, configSvc, settingsService)
			if !settingsService.Get().Updater.AutoRestart {
				slog.Info(i18n.T("log.updater_auto_restart_disabled"))
				notifySvc.Notify(notifications.NotificationOptions{
					ID:       "kai-update-ready",
					Title:    i18n.T("notification.update_ready_title"),
					Subtitle: i18n.T("notification.update_ready_subtitle"),
				})
				return
			}
			go func() {
				// 稍等片刻让日志与界面落盘，再走 updater 的 helper 替换流程。
				time.Sleep(500 * time.Millisecond)
				if err := app.Updater.Restart(context.Background()); err != nil {
					slog.Error(i18n.T("log.updater_restart_failed"), "error", err)
				}
			}()
		})
		// 更新窗口发来 ready 握手（页面加载完成）：打一条诊断日志，并在 macOS 把窗口顶到前台。
		// updater 内置窗口由框架以 makeKeyAndOrderFront: 显示，不激活 app；Kai 默认 Accessory，
		// 从托盘点「检查更新」或定时检查开窗时不是 active app，窗口会压在前台应用后面。
		// 补一次 Focus()：内含 activateIgnoringOtherApps:，与 showAndFocus 呼出主窗口同一机制。
		// 托盘点击与定时检查走同一条开窗路径，在此统一处理；Windows 无此排序规则，保持原行为。
		app.Event.On(updater.EventWindowReady, func(e *application.CustomEvent) {
			slog.Debug(i18n.T("log.updater_window_ready"))
			if runtime.GOOS != "darwin" {
				return
			}
			if w := findUpdaterWindow(app); w != nil {
				w.Focus()
			}
		})
	}

	// 前端匿名统计事件上报：前端 UI 事件（设置页打开、开关切换）经此事件转交 Go 统一上报，
	// 避免在前端 webview 里加载 posthog-js，前后端共用同一匿名设备 ID。
	app.Event.On("kai:analytics:track", func(e *application.CustomEvent) {
		m, ok := e.Data.(map[string]any)
		if !ok {
			return
		}
		ev, _ := m["event"].(string)
		if ev == "" {
			return
		}
		props, _ := m["props"].(map[string]any)
		analytics.Track(ev, props)
	})

	// 应用退出：清理 httplog 资源（停止定时清理 + 关闭数据库），并冲刷统计上报。
	app.OnShutdown(func() {
		appSvc.ServiceShutdown()
		analytics.Close()
	})

	// 系统主题变更（Wails3 官方 events.Common.ThemeChanged，跨平台由原生实现）。
	// 官方文档要求用 app.Event.OnApplicationEvent 监听系统级事件（非普通 Event.On）。
	// 回调里用 systemIsDark 读平台原生当前外观（macOS 读 NSApp.effectiveAppearance，
	// 避免 NSUserDefaults 在通知到达瞬间未刷新读到旧值；Windows 读注册表），
	// 再通过统一的 EventThemeChanged 转发出去（webview 内 matchMedia 在 macOS 不可靠）。
	// payload 同时带用户配置模式 mode 与系统真实外观 theme，前端一个事件即可处理 auto 跟随。
	app.Event.OnApplicationEvent(events.Common.ThemeChanged, func(event *application.ApplicationEvent) {
		if configSvc.Theme() == string(model.ThemeAuto) {
			tray.SetIcon(selectTrayIcon(app))
		}
		sysTheme := model.ThemeLight
		if systemIsDark(app) {
			sysTheme = model.ThemeDark
		}
		app.Event.Emit(kevents.EventThemeChanged, kevents.ThemeChangedPayload{
			Mode:  configSvc.Theme(),
			Theme: string(sysTheme),
		})
	})

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

// updaterCheckInterval 把设置项 updater.check_interval_hours（小时）换算为
// updater.Config.CheckInterval；<= 0 返回 0，表示关闭框架的周期检查。
func updaterCheckInterval(hours int) time.Duration {
	if hours <= 0 {
		return 0
	}
	return time.Duration(hours) * time.Hour
}

// findUpdaterWindow 返回 updater 框架创建的内置升级窗口，未开窗时返回 nil。
// Wails 不暴露该窗口句柄，窗口名也由框架自动生成（window-N），
// 只能排除应用自有的三个命名窗口后取剩下的那个。
func findUpdaterWindow(app *application.App) application.Window {
	for _, w := range app.Window.GetAll() {
		switch w.Name() {
		case model.WindowSettings, model.WindowTranslate, model.WindowScreenshot:
		default:
			return w
		}
	}
	return nil
}

// 包级窗口/tray 引用，便于语言变更时重建菜单
var (
	tray             *application.SystemTray
	translateWindow  application.Window
	settingsWindow   application.Window
	screenshotWindow application.Window
	// appMenuReady 标记 Wails 已完成启动（common:ApplicationStarted）。
	// 启动阶段（app.running 仍为 false）调用 SetApplicationMenu 时，Wails 的
	// Menu.Update 会提前返回、menuImpl 保持 nil，随后类型断言 panic
	// （application_darwin_purego.go 的 setApplicationMenu），故此前只重建托盘菜单。
	appMenuReady atomic.Bool
)

// showScreenshotWindow 呼出截图翻译窗口并置于前台（红 X 仅隐藏，不销毁）。
// 与 ShowTranslateWindow 机制一致（service.showAndFocus）：连续两次 Show() 建 impl+真正 show，再 Focus()。
// 整个序列包在 InvokeAsync 主线程闭包内执行，避免后台 goroutine 直调 Wails 原生窗口方法触发线程问题。
func showScreenshotWindow() {
	if screenshotWindow == nil {
		return
	}
	application.InvokeAsync(func() {
		screenshotWindow.Show()
		screenshotWindow.Show()
		screenshotWindow.Focus()
	})
}

func registerTray(app *application.App, hm *hotkey.Manager, configSvc *service.ConfigWrapper, ss *settings.Service) {
	tray = app.SystemTray.New()
	tray.SetIcon(selectTrayIcon(app))
	// 不要用 AttachWindow：macOS 上点击托盘激活 app 时会连带恢复(settings)等所有窗口。
	// 改为手动 toggle 主窗口，避免一次性打开全部窗口。
	tray.OnClick(func() {
		if settingsWindow.IsVisible() {
			settingsWindow.Hide()
		} else {
			service.ShowSettingsWindow(app)
		}
	})
	buildTrayMenu(app, hm, configSvc, ss)
}

// fillMenu 用当前语言把菜单项填充到 menu。托盘菜单与应用菜单共用这一份实现，
// 保证两处入口、顺序、勾选状态与启用逻辑完全一致（版本号 → 翻译入口 → 自启/设置 →
// 更新相关 → 退出）。withShortcuts 为 true 时给「设置」「退出」补上系统习惯的快捷键
// （仅应用菜单需要，托盘菜单不展示快捷键）。
func fillMenu(app *application.App, menu *application.Menu, hm *hotkey.Manager, configSvc *service.ConfigWrapper, ss *settings.Service, withShortcuts bool) {
	// lang 取空串，由 i18n.T 回退到 SetLocale 设置的全局语言（含 auto 解析），
	// 确保语言广播后即时重建菜单用最新语言，不依赖配置落盘时序。
	// 第一项：应用名称 + 当前版本号（带 v 前缀，见 displayVersion），禁用状态（不可点击）
	menu.Add(i18n.T("app.name_version", "Version", displayVersion())).SetEnabled(false)
	// 分隔符隔开
	menu.AddSeparator()
	// 根据快捷键启用状态动态添加菜单项：输入翻译 / 截图翻译。
	// 两项之间按需补分隔符，保持与「设置」之间始终有分隔。
	cfg := configSvc.GetConfig()
	inputEnabled := cfg != nil && cfg.Hotkeys.Input.Enabled
	screenshotEnabled := cfg != nil && cfg.Hotkeys.Screenshot.Enabled
	// 始终显示「输入翻译」「截图翻译」两项，但按启用状态决定可点（禁用=置灰）。
	// 直接隐藏会让用户看不见功能入口，置灰更直观：知道有此功能，只是当前未启用。
	menu.Add(i18n.T("menu.input_translate")).SetEnabled(inputEnabled).OnClick(func(ctx *application.Context) {
		// 等效于按下「输入翻译」快捷键：走复制键/系统取词分支并投递输入框。
		hm.TriggerInput()
	})
	menu.Add(i18n.T("menu.screenshot_translate")).SetEnabled(screenshotEnabled).OnClick(func(ctx *application.Context) {
		// 等效于按下「截图翻译」快捷键：区域截图→OCR→翻译→呼起截图窗口。
		hm.TriggerScreenshot()
	})
	// 翻译类菜单项与下方「设置」之间补一个分隔符
	menu.AddSeparator()
	// 开机自启开关：紧贴「设置」上方。勾选状态由 Wails Autostart 库当前状态决定，
	// 点击由框架自动翻转 checked，回调中调库 Enable/Disable（库自身管理持久化）。
	if enabled, err := service.IsAutoStartEnabled(app); err == nil {
		menu.AddCheckbox(i18n.T("menu.auto_start"), enabled).OnClick(func(ctx *application.Context) {
			if ctx.IsChecked() {
				if e := service.EnableAutoStart(app); e != nil {
					slog.Warn(i18n.T("log.autostart_enable_failed"), slog.String("error", e.Error()))
				}
			} else {
				if e := service.DisableAutoStart(app); e != nil {
					slog.Warn(i18n.T("log.autostart_disable_failed"), slog.String("error", e.Error()))
				}
			}
		})
	}
	// 设置，打开设置窗口
	settingsItem := menu.Add(i18n.T("menu.settings")).OnClick(func(ctx *application.Context) {
		service.ShowSettingsWindow(app)
	})
	if withShortcuts {
		settingsItem.SetAccelerator("CmdOrCtrl+,")
	}
	// 分隔符隔开
	menu.AddSeparator()
	// 检查更新：先呼出设置界面（三平台统一），再执行检查更新（与设置页按钮同一套 CheckAndInstall 流程）。
	// 用户既看到设置界面，也会看到更新窗口；CheckAndInstall 含网络检查与数十 MB 下载，
	// 必须在后台 goroutine 执行，避免阻塞托盘回调（主线程）导致 UI 冻结、更新窗口收不到事件。
	menu.Add(i18n.T("menu.check_update")).OnClick(func(ctx *application.Context) {
		service.ShowSettingsWindow(app)
		// 把设置界面导到「通用」tab（检查更新按钮所在处），避免停留在上次的其它 tab。
		app.Event.Emit(kevents.EventSettingsTab, "general")
		if app.Updater.State() == updater.StateUnconfigured {
			return
		}
		go func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error(i18n.T("log.check_update_panic"), "panic", r)
				}
			}()
			if err := app.Updater.CheckAndInstall(context.Background()); err != nil {
				slog.Warn(i18n.T("log.check_update_failed"), "error", err)
			}
		}()
	})
	// 预发布版更新通道开关：紧贴「检查更新」，切换后写回设置并持久化。
	// 初始勾选状态读当前配置；点击由 Wails 自动翻转 checked，回调里读新值落盘。
	menu.AddCheckbox(i18n.T("menu.prerelease"), ss.Get().Updater.Prerelease).OnClick(func(ctx *application.Context) {
		ss.Get().Updater.Prerelease = ctx.IsChecked()
		if err := ss.Save(); err != nil {
			slog.Error(i18n.T("log.save_prerelease_failed"), slog.String("error", err.Error()))
		}
	})
	// 更新已下载待安装（updater ready）：提供手动重启入口，紧贴「退出」上方。
	// 动态项：仅当 updater 处于 ready 状态时才加入菜单；首次就绪时由
	// updater.EventUpdateReady 的监听触发 rebuildTrayMenu，把该项显示出来。
	if app.Updater.State() == updater.StateReady {
		menu.Add(i18n.T("menu.restart_install_update")).OnClick(func(ctx *application.Context) {
			go func() {
				if err := app.Updater.Restart(context.Background()); err != nil {
					slog.Error(i18n.T("log.updater_restart_failed"), "error", err)
				}
			}()
		})
	}
	// 分隔符隔开
	menu.AddSeparator()
	quitItem := menu.Add(i18n.T("menu.quit")).OnClick(func(ctx *application.Context) {
		app.Quit()
	})
	if withShortcuts {
		quitItem.SetAccelerator("CmdOrCtrl+q")
	}
}

// buildTrayMenu 用当前语言构建托盘菜单（语言/快捷键启用状态变更时重建）。
// 菜单项按配置中对应快捷键的「是否启用」动态显示：仅启用时才加入托盘菜单。
func buildTrayMenu(app *application.App, hm *hotkey.Manager, configSvc *service.ConfigWrapper, ss *settings.Service) {
	trayMenu := app.Menu.New()
	fillMenu(app, trayMenu, hm, configSvc, ss, false)
	tray.SetMenu(trayMenu)
	tray.SetTooltip(i18n.T("menu.tooltip"))
}

// registerAppMenu 构建应用程序菜单。macOS 表现为菜单栏，菜单项与托盘菜单保持一致；
// Windows/Linux 的菜单栏需窗口开启 UseApplicationMenu 才显示，此处不做处理。
func registerAppMenu(app *application.App, hm *hotkey.Manager, configSvc *service.ConfigWrapper, ss *settings.Service) {
	if runtime.GOOS != "darwin" {
		return
	}
	// 启动前设置是安全的：此时 app.impl 尚未创建，Wails 在 Run 的启动流程中统一应用该菜单。
	buildAppMenu(app, hm, configSvc, ss)
	// 启动完成后才允许重建（见 appMenuReady 注释），并把启动期间可能错过的事件补建一次。
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(e *application.ApplicationEvent) {
		appMenuReady.Store(true)
		buildAppMenu(app, hm, configSvc, ss)
	})
}

// buildAppMenu 用当前语言重建应用程序菜单（语言/快捷键启用状态/更新状态变更时重建）。
// macOS 菜单栏第一项固定展示应用名（由系统决定标题），其内容与托盘菜单完全一致。
func buildAppMenu(app *application.App, hm *hotkey.Manager, configSvc *service.ConfigWrapper, ss *settings.Service) {
	menu := app.Menu.New()
	fillMenu(app, menu.AddSubmenu(buildinfo.AppName), hm, configSvc, ss, true)
	// 标准编辑菜单（撤销/重做/剪切/复制/粘贴/全选）。macOS 上系统快捷键
	//（Cmd+C/V/X/A/Z 等）与文本框右键菜单项都依赖菜单项的 accelerator / 响应链，
	// 缺失该菜单会导致应用内复制、粘贴等失效。
	menu.AddRole(application.EditMenu)
	// 帮助菜单：关于（应用名 + 版本 + 提交）。
	helpSubmenu := menu.AddSubmenu(i18n.T("menu.help"))
	helpSubmenu.Add(i18n.T("menu.about")).OnClick(func(ctx *application.Context) {
		aboutMsg := fmt.Sprintf("%s\n\n%s: %s", buildinfo.AppName, i18n.T("menu.version"), displayVersion())
		if buildinfo.GitCommit != "" {
			aboutMsg += fmt.Sprintf("\n%s: %s", i18n.T("menu.commit"), buildinfo.GitCommit)
		}
		app.Dialog.Info().SetTitle(i18n.T("menu.about")).SetMessage(aboutMsg).Show()
	})
	app.Menu.SetApplicationMenu(menu)
}

// rebuildTrayMenu 语言/快捷键启用状态/更新状态变更时重建托盘菜单（动态显示菜单项），
// 启动完成后再一并重建应用菜单，保证两处展示一致。
func rebuildTrayMenu(app *application.App, hm *hotkey.Manager, configSvc *service.ConfigWrapper, ss *settings.Service) {
	if tray == nil || translateWindow == nil || settingsWindow == nil {
		return
	}
	buildTrayMenu(app, hm, configSvc, ss)
	if appMenuReady.Load() {
		buildAppMenu(app, hm, configSvc, ss)
	}
}

// selectTrayIcon 根据系统暗色状态选择托盘图标。使用 Wails3 Environment API
// 探测当前外观，跨平台可靠。预留暗色图标分支：补 build/darwin/trayicon_dark.png
// 并在下方 embed 后即可自动跟随系统暗色。
func selectTrayIcon(app *application.App) []byte {
	// 预留暗色图标分支：补 build/darwin/trayicon_dark.png 并在上方 embed 后即可跟随系统暗色。
	// if app != nil && app.Env.IsDarkMode() && len(trayIconDark) > 0 {
	// 	return trayIconDark
	// }
	return trayIcon
}

// initLogging 将 slog 默认 logger 输出到 dataDir/logs/kai.log（按天滚动），
// 同时多路写 stderr 方便开发期终端查看。日志等级完全由 settings.json 的 log.level 控制
// （启动后 applyLogConfig 应用，不做任何 dev/正式的区别覆盖）。
// 返回 *logutil.Rotator，供设置热更新时动态调整级别 / 清理策略。
func initLogging(homeDir string, logCfg settings.LogConfig) *logutil.Rotator {
	logLevel := logutil.ParseLevel(logCfg.Level)
	logDir := buildinfo.LogDir(homeDir)
	rotator, err := logutil.NewRotator(logDir, logLevel, logCfg.RetentionDays, logCfg.Compress)
	if err != nil {
		// 目录/文件不可用：降级为仅 stderr，保证应用仍能启动并记录关键日志。
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel})))
		log.Printf(i18n.T("log.rotate_log_init_failed"), err)
		return rotator
	}
	slog.SetDefault(slog.New(rotator.Handler()))
	log.Printf(i18n.T("log.log_initialized"), filepath.Join(logDir, "kai.log"))
	return rotator
}

// applyLogConfig 依据 settings.LogConfig 动态调整运行日志等级与清理策略。
// 等级完全由设置文件（settings.json 的 log.level）控制，不做任何 dev/正式的区别覆盖。
// dataDir 用于把同一套配置（目录 + 等级/保留天数/压缩）同步给 Swift 桥接层，
// 使 kai-bridge.log、frontend.log 与主应用日志 kai.log 使用相同策略（等级过滤、按天滚动、清理、压缩）。
func applyLogConfig(r *logutil.Rotator, fl *logutil.FrontendLogService, cfg settings.LogConfig, homeDir string) {
	if r == nil {
		return
	}
	level := logutil.ParseLevel(cfg.Level)
	r.SetLevel(level)
	r.UpdateRetention(cfg.RetentionDays, cfg.Compress)
	if fl != nil {
		fl.SetLevel(level)
	}
	// 同步给 Swift 桥接层（kai-bridge.log），等级同样来自设置文件。
	engine.SetLogConfig(buildinfo.LogDir(homeDir), cfg.Level, cfg.RetentionDays, cfg.Compress)
	// 同步当前界面语言，使桥接层调试日志随系统语言切换中/英文。
	engine.SetBridgeLocale(i18n.GetLocale())
	slog.Info(i18n.T("log.log_config_applied"), "level", level.String(), "retention_days", cfg.RetentionDays, "compress", cfg.Compress)
}
