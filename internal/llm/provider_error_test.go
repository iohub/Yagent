package llm

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
)

// anthropicSampleErr 走引擎真实入口（parseErrorResponse）解析一份真实的 Anthropic 错误响应，
// 而不是手搓错误类型 —— 判定要覆盖"响应体 → 结构化错误"这一段。
func anthropicSampleErr(t *testing.T, status int, body string) error {
	t.Helper()
	resp := &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
	return (&AnthropicEngine{}).parseErrorResponse(resp)
}

// TestIsContextLengthExceeded 钉住"上下文超长"的判定口径：状态码 + 特征两者都要命中。
// 普通 400（鉴权失败、参数错误）与 429/5xx 一律不许判成超长 —— 误判会让 Director
// 白白做一次 90 秒的紧急摘要压缩，还把上下文压掉。
func TestIsContextLengthExceeded(t *testing.T) {
	anthTooLong := `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 213456 tokens > 200000 maximum"}}`
	anthAuth := `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`
	anthPlain := `<html><body>413 Request Entity Too Large</body></html>`

	// OpenAI SDK 的 Error() 会解引用 Request/Response，这些样例只喂给判定函数（不调 Error()）。
	openaiTooLong := &openai.Error{
		StatusCode: 400, Code: "context_length_exceeded", Type: "invalid_request_error",
		Message: "This model's maximum context length is 128000 tokens. However, your messages resulted in 130500 tokens.",
	}
	openaiBadKey := &openai.Error{
		StatusCode: 400, Code: "invalid_api_key", Type: "invalid_request_error",
		Message: "Incorrect API key provided.",
	}
	openaiTooLong500 := &openai.Error{
		StatusCode: 500, Code: "context_length_exceeded",
		Message: "maximum context length exceeded",
	}

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"anthropic prompt too long 400", anthropicSampleErr(t, 400, anthTooLong), true},
		{"anthropic 普通 400（鉴权失败）", anthropicSampleErr(t, 400, anthAuth), false},
		{"anthropic 413 无 error 字段", anthropicSampleErr(t, 413, anthPlain), false},
		{"openai context_length_exceeded 400", openaiTooLong, true},
		{"openai 普通 400（invalid api key）", openaiBadKey, false},
		{"openai 被 %w 包装后仍可判", fmt.Errorf("openai chat completion: %w", openaiTooLong), true},
		{"5xx 即使带超长 code 也不判", openaiTooLong500, false},
		{"无状态码的裸错误：泛词不算", errors.New("context length"), false},
		{"无状态码的裸错误：特指短语算", errors.New("prompt is too long: 213456 tokens > 200000 maximum"), true},
		{"网关 413（§ProviderHTTPError）", &ProviderHTTPError{Provider: "gw", StatusCode: 413,
			Message: "request entity too large: too many tokens"}, true},
	}
	for _, tt := range tests {
		if got := IsContextLengthExceeded(tt.err); got != tt.want {
			t.Errorf("%s: IsContextLengthExceeded() = %v, want %v (err=%v)", tt.name, got, tt.want, tt.err)
		}
	}
}

// TestAnthropicParseErrorResponseKeepsWording 钉住结构化改造没有改文案：
// ProviderHTTPError.Error() 必须与改动前的 fmt.Errorf 逐字一致（日志与取证都读它）。
func TestAnthropicParseErrorResponseKeepsWording(t *testing.T) {
	body := `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 213456 tokens > 200000 maximum"}}`
	err := anthropicSampleErr(t, 400, body)
	want := "anthropic API error (status 400): invalid_request_error - prompt is too long: 213456 tokens > 200000 maximum"
	if err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
	raw := anthropicSampleErr(t, 502, "bad gateway")
	if got, want := raw.Error(), "anthropic API error (status 502): bad gateway"; got != want {
		t.Errorf("裸 body 的 Error() = %q, want %q", got, want)
	}
}
