//go:build !darwin && !windows

package main

import "github.com/wailsapp/wails/v3/pkg/application"

func setWindowTheme(application.Window, bool) {}
