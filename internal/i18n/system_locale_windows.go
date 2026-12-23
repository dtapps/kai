//go:build windows

package i18n

import "syscall"

func init() {
	platformLocale = func() string {
		ret, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage").Call()
		langID := uint16(ret) & 0x3ff
		switch langID {
		case 0:
			return ""
		case 0x04:
			return "zh-CN"
		default:
			return "en-US"
		}
	}
}
