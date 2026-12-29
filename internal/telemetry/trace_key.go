package telemetry

// trace_key.go — trace 落盘文件的 key：session_id（净化后）优先，无 session 回退日期。
//
// 文件命名契约（设计文档 §9）：
//
//	<session_id>.jsonl          span 的单个 OTLP JSON 信封（session_id 来自 ctx 上的
//	                            telemetry.WithSessionID，净化后作文件名）
//	<date>.jsonl                无 session 的路径（如 HTTP）回退为按本地日期命名
//	<date>.metrics.jsonl        指标 NDJSON，始终按日期命名（与 trace 分家不变）
//
// 净化只保留 [A-Za-z0-9_-]，其余字符折叠成 '_' —— 保证拼出来的文件名永远是单层文件名
// （没有路径分隔符 / 空白 / 控制字符），也不会撞上 <date>.metrics.jsonl 的后缀
// （'.' 不在白名单里）。本地实现，不引其他业务包（本包硬约束：只 import 标准库 +
// supervise/util 两个叶子包）。

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// maxTraceKeyLen 是净化后 key 的长度上限（防止超长 session_id 撑爆文件名）。
// 超限时截断并追加原串的短哈希 —— 两个不同 session 截断后不会合并进同一个文件。
const maxTraceKeyLen = 128

// traceFileKey 决定一条 span 落到哪个 trace 文件的 key：
//
//	session_id 非空 → 净化后的 session_id（<key>.jsonl）；
//	session_id 为空（或净化后为空）→ 本地日期 date（<date>.jsonl，与改造前一致）。
//
// date 由调用方从 time.Now() 取（与 metric 文件同一份本地日期口径）。
func traceFileKey(sessionID, date string) string {
	if sessionID == "" {
		return date
	}
	key := sanitizeTraceKey(sessionID)
	if key == "" {
		return date
	}
	return key
}

// sanitizeTraceKey 把任意 session_id 净化成安全的文件名 key：
//   - 只保留 ASCII 字母、数字、'-'、'_'，其余字符（路径分隔符、'.'、空白、控制字符、
//     非 ASCII 等）折叠成一个 '_'（连续多个只会得到一个）；
//   - 首尾的 '_' 剪掉；结果是空串（原串全是非法字符）时返回 ""，由调用方回退日期；
//   - 超过 maxTraceKeyLen 时截断到上限并追加原串 sha256 的前 4 字节（8 位 hex），
//     避免两个长 session_id 截断后撞车。
func sanitizeTraceKey(raw string) string {
	var b strings.Builder
	b.Grow(min(len(raw), maxTraceKeyLen+1))
	lastUnderscore := false
	for _, r := range raw {
		if b.Len() > maxTraceKeyLen {
			break // 已经超限：剩余部分不再搬运，下面统一做截断 + 哈希
		}
		keep := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if keep {
			b.WriteRune(r)
			lastUnderscore = r == '_'
			continue
		}
		if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	key := strings.Trim(b.String(), "_")
	if key == "" {
		return ""
	}
	if len(key) > maxTraceKeyLen {
		// 白名单只含 ASCII，按字节截断不会切开多字节字符。
		sum := sha256.Sum256([]byte(raw))
		key = key[:maxTraceKeyLen-9] + "_" + hex.EncodeToString(sum[:4])
	}
	return key
}
