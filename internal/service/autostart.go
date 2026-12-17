package service

import (
	"errors"
	"fmt"
	"log/slog"

	"cnb.cool/dtapp/kai/internal/i18n"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// errAutostartFallbackUnsupported 表示当前平台没有 LaunchAgent 回退机制。
var errAutostartFallbackUnsupported = errors.New("autostart fallback unsupported")

// EnableAutoStart 启用开机自启。
// macOS 13+ 的 .app 包默认走 SMAppService，未有效代码签名（当前为 ad-hoc 签名）时会被系统拒绝；
// 失败后回退到 LaunchAgent plist（不依赖代码签名）保证自启动可用。
func EnableAutoStart(app *application.App) error {
	if app == nil {
		return errors.New("autostart: app not ready")
	}
	err := app.Autostart.Enable()
	if err == nil {
		return nil
	}
	fallbackErr := enableAutostartFallback()
	if fallbackErr == nil {
		slog.Warn(i18n.T("log.autostart_fallback_launchagent", "Error", err), slog.String("error", err.Error()))
		return nil
	}
	if errors.Is(fallbackErr, errAutostartFallbackUnsupported) {
		return err
	}
	return fmt.Errorf("%w; %w", err, fallbackErr)
}

// DisableAutoStart 关闭开机自启：同时清理 Wails 原生注册项与 LaunchAgent 回退 plist。
func DisableAutoStart(app *application.App) error {
	if app == nil {
		return errors.New("autostart: app not ready")
	}
	wailsErr := app.Autostart.Disable()
	fallbackErr := disableAutostartFallback()
	if errors.Is(fallbackErr, errAutostartFallbackUnsupported) {
		return wailsErr
	}
	if fallbackErr != nil {
		if wailsErr != nil {
			return fmt.Errorf("%w; %w", wailsErr, fallbackErr)
		}
		return fallbackErr
	}
	return wailsErr
}

// IsAutoStartEnabled 返回当前开机自启状态：Wails 注册状态或 LaunchAgent 回退 plist 任一存在即启用。
func IsAutoStartEnabled(app *application.App) (bool, error) {
	if app == nil {
		return false, nil
	}
	enabled, err := app.Autostart.IsEnabled()
	if enabled {
		return true, nil
	}
	if autostartFallbackEnabled() {
		return true, nil
	}
	return false, err
}
