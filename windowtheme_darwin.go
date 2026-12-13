//go:build darwin

package main

import (
	"unsafe"

	"github.com/ebitengine/purego/objc"
	"github.com/wailsapp/wails/v3/pkg/application"
)

var (
	windowSetAppearance  = objc.RegisterName("setAppearance:")
	appearanceNamed      = objc.RegisterName("appearanceNamed:")
	stringWithUTF8String = objc.RegisterName("stringWithUTF8String:")
)

func setWindowTheme(window application.Window, dark bool) {
	if window == nil {
		return
	}
	nativeWindow := window.NativeWindow()
	if nativeWindow == nil {
		return
	}

	application.InvokeAsync(func() {
		name := "NSAppearanceNameAqua"
		if dark {
			name = "NSAppearanceNameDarkAqua"
		}
		namePointer := uintptr(unsafe.Pointer(unsafe.StringData(name + "\x00"))) //nolint:gosec // 与 Objective-C 交互所必需，需传 C 字符串指针
		nsString := objc.ID(objc.GetClass("NSString")).Send(stringWithUTF8String, namePointer)
		appearance := objc.ID(objc.GetClass("NSAppearance")).Send(appearanceNamed, nsString)
		if appearance != 0 {
			objc.ID(nativeWindow).Send(windowSetAppearance, appearance)
		}
	})
}
