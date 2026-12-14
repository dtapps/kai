//go:build windows

package main

import (
	"cnb.cool/dtapp/kai/internal/model"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
)

// setWindowTheme 按主题模式切换窗口标题栏外观。
// auto 时读取注册表当前系统外观（WM_SETTINGCHANGE 到达时注册表已更新，可靠），
// light/dark 直接用固定值，不读系统。
func setWindowTheme(window application.Window, mode model.Theme) {
	if window == nil {
		return
	}
	hwnd := uintptr(window.NativeWindow())
	if hwnd == 0 {
		return
	}
	application.InvokeAsync(func() {
		var dark bool
		switch mode {
		case model.ThemeLight:
			dark = false
		case model.ThemeDark:
			dark = true
		default:
			dark = w32.IsCurrentlyDarkMode()
		}
		w32.SetTheme(hwnd, dark)
	})
}

// systemIsDark 读取 Windows 当前系统外观（注册表 Personalize\AppsUseLightTheme）。
// WM_SETTINGCHANGE 到达时注册表已更新，此值即系统真实主题。
func systemIsDark(*application.App) bool {
	return w32.IsCurrentlyDarkMode()
}
