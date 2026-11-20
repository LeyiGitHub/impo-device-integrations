package phase6

import "testing"

func TestNormalizePresentationText(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "emphasis and inline code", input: "**重点**：`不要读星号`。", want: "重点：不要读星号。"},
		{name: "heading quote and bullet", input: "# 标题\n> - 内容", want: "标题\n内容"},
		{name: "markdown link", input: "请看[使用说明](https://example.com/guide)。", want: "请看使用说明。"},
		{name: "table separator", input: "左侧 | 右侧", want: "左侧，右侧"},
		{name: "format only", input: "**`__~~", want: ""},
		{name: "emoji only", input: "😊🎉", want: ""},
		{name: "emoji with words", input: "好呀😊", want: "好呀😊"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := NormalizePresentationText(test.input); got != test.want {
				t.Fatalf("NormalizePresentationText(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}
