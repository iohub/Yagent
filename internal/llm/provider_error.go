package llm

import (
	"errors"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v3"
)

// ProviderHTTPError 是 provider 返回非 2xx 响应时的结构化错误：保留 HTTP 状态码与
// 响应体里的 error.code / error.type / message。
//
// 存在的理由：上层要能区分"上下文超长"与同状态码的其他失败 —— 普通 400 的参数错误、
// 鉴权失败也都是 400。引擎原来把三者拼成一句字符串（fmt.Errorf），状态码与 error.type
// 就此丢失，判定只能靠猜文案（见 IsContextLengthExceeded）。
//
// 只做加法：Error() 与引擎原来的文案逐字一致，读文案的日志/测试不受影响。
type ProviderHTTPError struct {
	// Provider 是引擎标识（如 "anthropic"），只用于把 Error() 拼成与原来一致的文案。
	Provider   string
	StatusCode int
	Code       string
	Type       string
	Message    string
	// Raw 是响应体原文：解析不出 error.message 时用它拼文案。
	Raw string
}

func (e *ProviderHTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s API error (status %d): %s - %s", e.Provider, e.StatusCode, e.Type, e.Message)
	}
	return fmt.Sprintf("%s API error (status %d): %s", e.Provider, e.StatusCode, e.Raw)
}

// contextLengthStatusCodes 是"请求被拒"这一类里可能表示上下文超长的状态码：
// 400 Bad Request（OpenAI / Anthropic 都是它）、413 Payload Too Large（网关）、
// 422 Unprocessable Entity（部分网关把校验失败记成它）。
// 429 与 5xx **不在**其中：那是限流与服务端故障，重试/退避才是它们的处理方式。
func contextLengthStatusCode(status int) bool {
	switch status {
	case 400, 413, 422:
		return true
	}
	return false
}

// contextLengthMarkers 是与状态码一起看的特征短语（全小写）。状态码属于上面那一类时，
// 用它匹配 error.code / error.type / message 任意一处。
var contextLengthMarkers = []string{
	"context_length_exceeded",
	"context length exceeded",
	"maximum context length",
	"context length",
	"context window",
	"prompt is too long",
	"input length",
	"too many tokens",
	"reduce the length of the messages",
	"reduce the length of your messages",
}

// contextLengthMarkersNoStatus 是**拿不到状态码时**才用的保守清单：只留不会被普通
// 400 用到的说法（"context length"/"input length"/"too many tokens" 这类泛词一律不认）。
// 存在的理由是 fallback.go 把所有 provider 都失败的那条错误用 %v 拼文案，
// 最后一个 provider 的错误类型被丢掉了 —— 那时除了文案没有别的可看。
var contextLengthMarkersNoStatus = []string{
	"context_length_exceeded",
	"context length exceeded",
	"maximum context length",
	"exceeds the context window",
	"prompt is too long",
	"reduce the length of the messages",
	"reduce the length of your messages",
}

// IsContextLengthExceeded 判定 err 是否表示 provider 因"上下文超长"拒绝了这次请求。
//
// 判定先走结构化信息（状态码 + 特征），再退回保守文案：
//   - 带状态码的 provider 错误（*ProviderHTTPError、*openai.Error，允许被 %w 包装）：
//     状态码必须在 400/413/422 里，**并且** code/type/message 命中特征短语。
//     "invalid api key" 这类普通 400 状态码在内但文案不命中 → false。
//   - 完全拿不到结构化错误时，只认 contextLengthMarkersNoStatus 里最不会误伤的说法。
//
// 这条判定是 Director 侧"上下文超长兜底压缩"的唯一入口（planner_provider_error.go），
// 不要在别处再抄一份字符串比较。
func IsContextLengthExceeded(err error) bool {
	if err == nil {
		return false
	}
	if status, code, typ, message, ok := providerErrorFields(err); ok {
		return contextLengthStatusCode(status) && containsContextLengthMarker(contextLengthMarkers, code, typ, message)
	}
	return containsContextLengthMarker(contextLengthMarkersNoStatus, err.Error())
}

// providerErrorFields 从已知的 provider 错误类型里取出判定要用的四个字段。
// errors.As 会穿过 %w 包装链（engine_openai.go 的 "openai chat completion: %w" 等）。
func providerErrorFields(err error) (status int, code, typ, message string, ok bool) {
	var httpErr *ProviderHTTPError
	if errors.As(err, &httpErr) && httpErr != nil {
		return httpErr.StatusCode, httpErr.Code, httpErr.Type, httpErr.Message, true
	}
	var apiErr *openai.Error
	if errors.As(err, &apiErr) && apiErr != nil {
		// 只读字段，不调 Error()：SDK 的 Error() 会解引用 Request/Response（二者可为 nil）。
		return apiErr.StatusCode, apiErr.Code, apiErr.Type, apiErr.Message, true
	}
	return 0, "", "", "", false
}

// containsContextLengthMarker 逐字段匹配（不拼接：拼接会在字段边界造出假命中）。
func containsContextLengthMarker(markers []string, fields ...string) bool {
	for _, field := range fields {
		if field == "" {
			continue
		}
		lower := strings.ToLower(field)
		for _, m := range markers {
			if strings.Contains(lower, m) {
				return true
			}
		}
	}
	return false
}
