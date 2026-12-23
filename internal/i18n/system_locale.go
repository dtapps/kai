package i18n

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"golang.org/x/text/language"
)

var platformLocale = func() string { return "" }

func systemLocale() Locale {
	if runtime.GOOS == "darwin" {
		if loc, ok := localeFromTag(macosPreferredLanguage()); ok {
			return loc
		}
	}
	if loc, ok := localeFromTag(platformLocale()); ok {
		return loc
	}
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if loc, ok := localeFromTag(os.Getenv(key)); ok {
			return loc
		}
	}
	return ZH_CN
}

func localeFromTag(s string) (Locale, bool) {
	s = strings.TrimSpace(s)
	if s == "" || s == "C" || s == "POSIX" {
		return "", false
	}
	if i := strings.IndexAny(s, ".@:"); i >= 0 {
		s = s[:i]
	}
	tag, err := language.Parse(strings.ReplaceAll(s, "_", "-"))
	if err != nil {
		return "", false
	}
	base, _ := tag.Base()
	if base.String() == "zh" {
		return ZH_CN, true
	}
	return EN_US, true
}

func macosPreferredLanguage() string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "defaults", "read", "-g", "AppleLanguages").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		line = strings.Trim(line, "(),\" ")
		if line == "" {
			continue
		}
		return line
	}
	return ""
}
