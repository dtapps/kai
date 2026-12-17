//go:build darwin

package service

import (
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/mac"
)

const autostartFallbackDefaultLabel = "net.dtapp.kai"

// fallback 创建 ~/Library/LaunchAgents/<Label>.plist 作为开机自启回退方案。
//
// macOS 13+ 且运行在 .app 包内时，Wails 优先走 SMAppService.mainAppService；
// 但未签名/仅 ad-hoc 签名的包会被系统拒绝（SMAppService 要求有效代码签名）。
// LaunchAgent 由用户级 launchd 加载，不依赖代码签名，可作为失败后的兜底。
// plist 中 ProgramArguments 首项与 Wails 的 resolvedExecutable 一致，
// 因此 Wails 的 Autostart.IsEnabled/Disable 仍能扫描并识别/清理该注册项。

func autostartFallbackLabel() string {
	id := strings.TrimSpace(mac.GetBundleID())
	if isValidAutostartLabel(id) {
		return id
	}
	return autostartFallbackDefaultLabel
}

func isValidAutostartLabel(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func autostartExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("autostart fallback: get executable path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved, nil
	}
	return exe, nil
}

func autostartFallbackPlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("autostart fallback: get home dir: %w", err)
	}
	return filepath.Join(home, "Library", "LaunchAgents", autostartFallbackLabel()+".plist"), nil
}

func autostartFallbackPlist(label, exe string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("  <dict>\n")
	b.WriteString("    <key>Label</key>\n")
	b.WriteString("    <string>" + xmlEscapeString(label) + "</string>\n")
	b.WriteString("    <key>ProgramArguments</key>\n")
	b.WriteString("    <array>\n")
	b.WriteString("      <string>" + xmlEscapeString(exe) + "</string>\n")
	b.WriteString("    </array>\n")
	b.WriteString("    <key>RunAtLoad</key>\n")
	b.WriteString("    <true/>\n")
	b.WriteString("    <key>KeepAlive</key>\n")
	b.WriteString("    <false/>\n")
	b.WriteString("  </dict>\n")
	b.WriteString("</plist>\n")
	return []byte(b.String())
}

func xmlEscapeString(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func writeAutostartPlist(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("autostart fallback: create LaunchAgents dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("autostart fallback: create temp plist: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("autostart fallback: write plist: %w", err)
	}
	if err := tmp.Chmod(0644); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("autostart fallback: rename plist: %w", err)
	}
	return nil
}

func launchctlAutostartBootstrap(path string) error {
	target := fmt.Sprintf("gui/%d", os.Getuid())
	return exec.Command("launchctl", "bootstrap", target, path).Run()
}

func launchctlAutostartBootout(path string) error {
	target := fmt.Sprintf("gui/%d", os.Getuid())
	return exec.Command("launchctl", "bootout", target, path).Run()
}

func enableAutostartFallback() error {
	exe, err := autostartExecutablePath()
	if err != nil {
		return err
	}
	path, err := autostartFallbackPlistPath()
	if err != nil {
		return err
	}
	if err := writeAutostartPlist(path, autostartFallbackPlist(autostartFallbackLabel(), exe)); err != nil {
		return err
	}
	// 立即在当前 GUI 会话加载；失败不阻断（下次登录仍会生效）。
	_ = launchctlAutostartBootstrap(path)
	return nil
}

func disableAutostartFallback() error {
	path, err := autostartFallbackPlistPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_ = launchctlAutostartBootout(path)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("autostart fallback: remove plist: %w", err)
	}
	return nil
}

func autostartFallbackEnabled() bool {
	path, err := autostartFallbackPlistPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}
