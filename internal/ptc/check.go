package ptc

import (
	"context"
	"fmt"
	"time"
)

// Limits 是 PTC 的运行时预算（§11.1 / §14）。零值字段由 withDefaults 按 DefaultLimits 补齐。
// 一份 Limits 会同时发给 runner（limits 帧）与宿主自己用（工具调用/emit/结果的硬上限）。
type Limits struct {
	Timeout          time.Duration
	MaxScriptBytes   int
	MaxLines         int
	MaxToolCalls     int
	MaxEmitBytes     int
	MaxResultBytes   int
	MaxDiagnostics   int
	MaxDiagBytes     int
	MaxCheckFailures int
	MemoryLimitMB    int
	Python           string
}

// DefaultLimits 是 §14 的默认值（与 ptc_runner.py 的 DEFAULT_LIMITS 逐项对齐）。
func DefaultLimits() Limits {
	return Limits{
		Timeout:          60 * time.Second,
		MaxScriptBytes:   24576,
		MaxLines:         800,
		MaxToolCalls:     32,
		MaxEmitBytes:     16384,
		MaxResultBytes:   262144,
		MaxDiagnostics:   20,
		MaxDiagBytes:     4096,
		MaxCheckFailures: 5,
		MemoryLimitMB:    0,
		Python:           "python3",
	}
}

// withDefaults 把零值字段补成默认值。MemoryLimitMB 的 0 本身就是默认值（不设 RLIMIT_AS）。
func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	out := l
	if out.Timeout <= 0 {
		out.Timeout = d.Timeout
	}
	if out.MaxScriptBytes <= 0 {
		out.MaxScriptBytes = d.MaxScriptBytes
	}
	if out.MaxLines <= 0 {
		out.MaxLines = d.MaxLines
	}
	if out.MaxToolCalls <= 0 {
		out.MaxToolCalls = d.MaxToolCalls
	}
	if out.MaxEmitBytes <= 0 {
		out.MaxEmitBytes = d.MaxEmitBytes
	}
	if out.MaxResultBytes <= 0 {
		out.MaxResultBytes = d.MaxResultBytes
	}
	if out.MaxDiagnostics <= 0 {
		out.MaxDiagnostics = d.MaxDiagnostics
	}
	if out.MaxDiagBytes <= 0 {
		out.MaxDiagBytes = d.MaxDiagBytes
	}
	if out.MaxCheckFailures <= 0 {
		out.MaxCheckFailures = d.MaxCheckFailures
	}
	if out.Python == "" {
		out.Python = d.Python
	}
	return out
}

// CheckSource 只跑 L0–L5 静态校验（不执行脚本）：spawn runner --check，发 init + source
// 两帧，读回 check_ok / check_failed。
//
// projectPath 只用于装配沙箱策略与推导脚本目录（校验不读磁盘上的脚本，源文走 source 帧）。
//
// 失败分两类：返回的 Diagnostics 非空 = 脚本有问题（这是正常结果，交给模型改）；
// 返回的 error 非 nil = 校验本身没跑成（RunnerMissing / LimitExceeded 超时 / Launch）。
func CheckSource(ctx context.Context, projectPath, name, source string, m Manifest, lim Limits) (Diagnostics, error) {
	lim = lim.withDefaults()
	runCtx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()

	sess, err := startSession(runCtx, projectPath, lim, "--check")
	if err != nil {
		if runCtx.Err() != nil {
			// ctx 先到期（Start 之前就死了）：按超时算，而不是 Launch。
			return Diagnostics{}, &Error{Code: CodeLimitExceeded, Message: fmt.Sprintf("PTC 校验超过 %s 被终止", lim.Timeout), Hint: "缩短脚本或减小 max_script_bytes 之外的开销"}
		}
		return Diagnostics{}, err
	}
	defer sess.Close()

	if err := sess.begin(name, m, lim, "main", nil, source); err != nil {
		return Diagnostics{}, err
	}
	// --check 模式 runner 读完 source 就开跑，不会再读 stdin；关掉让它读到 EOF。
	_ = sess.stdin.Close()

	limit := frameLimit(lim)
	for {
		f, readErr := sess.recv(limit)
		if readErr != nil {
			return Diagnostics{}, recvFailure(runCtx, readErr, sess)
		}
		switch f.Type {
		case "check_ok":
			return Diagnostics{}, nil
		case "check_failed":
			d := BudgetIssues(f.Issues, lim.MaxDiagnostics, lim.MaxDiagBytes)
			d.Elided += f.Elided
			return d, nil
		case "error":
			return Diagnostics{}, frameErrToError(f)
		}
		// 其余帧（不该出现在 --check 里）跳过，等下一条终止帧。
	}
}

// frameErrToError 把 runner 的 error 帧翻成 *Error（校验/执行都跑不成的兜底分支）。
func frameErrToError(f frame) *Error {
	msg := "runner 报错"
	kind := ""
	line := 0
	if f.Error != nil {
		if f.Error.Message != "" {
			msg = f.Error.Message
		}
		kind = f.Error.Kind
		line = f.Error.Line
	}
	if kind != "" {
		msg = fmt.Sprintf("%s（%s，第 %d 行）", msg, kind, line)
	}
	return &Error{Code: CodeLaunch, Message: msg, Hint: "runner 自身报错：确认 ptc_runner.py 与宿主同一版本"}
}
