//go:build darwin

package main

import (
	"unsafe"

	"cnb.cool/dtapp/kai/internal/model"
	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

var (
	windowSetAppearance  = objc.RegisterName("setAppearance:")
	appearanceNamed      = objc.RegisterName("appearanceNamed:")
	stringWithUTF8String = objc.RegisterName("stringWithUTF8String:")
	sharedApplication    = objc.RegisterName("sharedApplication")
	effectiveAppearance  = objc.RegisterName("effectiveAppearance")
	appearanceName       = objc.RegisterName("name")
	isEqualToString      = objc.RegisterName("isEqualToString:")
)

// setWindowTheme 按主题模式切换窗口标题栏外观。
// auto 时把窗口显式外观置空（传 nil），交由 AppKit 自动跟随系统外观：
// 系统主题变更通知（AppleInterfaceThemeChangedNotification）与 NSUserDefaults
// 的 AppleInterfaceStyle 更新之间存在时序差，若在通知里读取系统外观再设置固定值，
// 偶尔会读到旧值，导致标题栏与实际系统主题不一致。light/dark 用固定外观，不读系统。
func setWindowTheme(window application.Window, mode model.Theme) {
	if window == nil {
		return
	}
	nativeWindow := window.NativeWindow()
	if nativeWindow == nil {
		return
	}

	application.InvokeAsync(func() {
		var appearance objc.ID
		switch mode {
		case model.ThemeLight:
			appearance = newAppearance("NSAppearanceNameAqua")
		case model.ThemeDark:
			appearance = newAppearance("NSAppearanceNameDarkAqua")
		default:
			// nil = 回到系统默认外观，随系统主题自动切换
			appearance = 0
		}
		objc.ID(nativeWindow).Send(windowSetAppearance, appearance)
	})
}

// newAppearance 按名称构造 NSAppearance 对象；名称来自固定常量，无需释放。
func newAppearance(name string) objc.ID {
	return objc.ID(objc.GetClass("NSAppearance")).Send(appearanceNamed, newNSString(name))
}

// newNSString 把 Go 字符串转成 Objective-C NSString（+1 引用由自动释放池回收）。
func newNSString(s string) objc.ID {
	namePointer := uintptr(unsafe.Pointer(unsafe.StringData(s + "\x00"))) //nolint:gosec // 与 Objective-C 交互所必需，需传 C 字符串指针
	return objc.ID(objc.GetClass("NSString")).Send(stringWithUTF8String, namePointer)
}

// systemIsDark 读取 AppKit 当前系统外观（NSApp.effectiveAppearance）。
// 比 NSUserDefaults 的 AppleInterfaceStyle 更及时：系统主题变更通知到达时，
// NSUserDefaults 可能尚未刷新，直接读会偶发拿到旧值。必须在主线程读取。
func systemIsDark(*application.App) bool {
	return application.InvokeSyncWithResult(func() bool {
		nsApp := objc.ID(objc.GetClass("NSApplication")).Send(sharedApplication)
		if nsApp == 0 {
			return false
		}
		appearance := nsApp.Send(effectiveAppearance)
		if appearance == 0 {
			return false
		}
		name := appearance.Send(appearanceName)
		if name == 0 {
			return false
		}
		return name.Send(isEqualToString, newNSString("NSAppearanceNameDarkAqua")) != 0
	})
}
