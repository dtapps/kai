//go:build darwin

package service

import (
	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	// NSApplicationActivationPolicyRegular：常规应用，显示 Dock 图标与菜单栏。
	activationPolicyRegular = 0
	// NSApplicationActivationPolicyAccessory：辅助应用，无 Dock 图标、无菜单栏。
	activationPolicyAccessory = 1
)

var (
	selSharedApplication   = objc.RegisterName("sharedApplication")
	selSetActivationPolicy = objc.RegisterName("setActivationPolicy:")
)

// ApplyDockIcon 在 macOS 上运行时切换 Dock 图标显示状态。
// AppKit 要求在主线程调用，经 application.InvokeSync 投递到主线程。
func ApplyDockIcon(show bool) {
	policy := activationPolicyAccessory
	if show {
		policy = activationPolicyRegular
	}
	application.InvokeSync(func() {
		nsApp := objc.ID(objc.GetClass("NSApplication")).Send(selSharedApplication)
		if nsApp == 0 {
			return
		}
		nsApp.Send(selSetActivationPolicy, policy)
	})
}
