package httpapi

import (
	"regexp"
	"strings"
)

// A device reply can inherit a concrete application URL from older dialogue
// context. Keep URLs in the written answer, but never read them character by
// character on the speaker. Links whose final path component is this device's
// ID get the entry instruction expected by device-addressed applications.
var spokenURLPattern = regexp.MustCompile(`https?://[^\s，。！？、；;）)"'<>]+`)

func spokenTextWithoutURLs(text, deviceID string) string {
	return spokenURLPattern.ReplaceAllStringFunc(text, func(link string) string {
		trimmed := strings.TrimRight(link, ".,:")
		suffix := link[len(trimmed):]
		if deviceID != "" && strings.HasSuffix(strings.TrimRight(trimmed, "/"), "/"+deviceID) {
			return "服务链接，在链接末尾加上设备 ID" + suffix
		}
		return "相关链接" + suffix
	})
}
