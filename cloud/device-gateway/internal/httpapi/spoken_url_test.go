package httpapi

import "testing"

func TestSpokenTextWithoutURLs(t *testing.T) {
	for _, tc := range []struct {
		name, input, deviceID, want string
	}{
		{"device entry", "打开 http://192.168.31.44:18116/dev-123 就能落子。", "dev-123", "打开 服务链接，在链接末尾加上设备 ID 就能落子。"},
		{"other link", "详情见 https://example.com/help。", "dev-123", "详情见 相关链接。"},
		{"plain speech", "打开服务链接，在链接末尾加上设备 ID。", "dev-123", "打开服务链接，在链接末尾加上设备 ID。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := spokenTextWithoutURLs(tc.input, tc.deviceID); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
