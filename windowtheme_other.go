//go:build !darwin && !windows

package main

import (
	"cnb.cool/dtapp/kai/internal/model"
	"github.com/wailsapp/wails/v3/pkg/application"
)

func setWindowTheme(application.Window, model.Theme) {}

// systemIsDark 无原生实现平台回退到 Wails 环境探测。
func systemIsDark(app *application.App) bool {
	return app != nil && app.Env.IsDarkMode()
}
