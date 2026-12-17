//go:build !darwin

package service

func enableAutostartFallback() error {
	return errAutostartFallbackUnsupported
}

func disableAutostartFallback() error {
	return errAutostartFallbackUnsupported
}

func autostartFallbackEnabled() bool {
	return false
}
