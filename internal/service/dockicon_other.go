//go:build !darwin

package service

// ApplyDockIcon 非 macOS 平台没有程序坞图标概念，空实现。
func ApplyDockIcon(bool) {}
