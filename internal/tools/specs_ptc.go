package tools

import (
	"fmt"
	"os/exec"

	"yagent/internal/config"
	"yagent/internal/ptc"
	"yagent/internal/toolspec"
)

// PTC（Programmatic Tool Calling）工具族的 Spec 声明（docs/ptc-design.md §5）。
//
// 六个工具一律 EffectPtc + Hot + CallerDirect：
//   - CallerDirect 是硬约束：它们永不出现在 PTC 脚本自己的 manifest 里，所以脚本
//     不可能递归调 ptc_run（Programmatic() 判据在 toolspec 侧由 Validate 兜住）；
//   - PathParams 为空：脚本名不是文件路径。路径加固完全在 internal/ptc 里，
//     模型只能给 ^[a-z0-9_]{1,40}$ 的名字，给不出目录；
//   - 只有 ptc_run 声明 NeedsAuth —— 其余五个要么只读（help/read/check），要么只动
//     /tmp/ptc 下的脚本文件（write/edit）。ptc_run 能跑任意本地 Python，
//     授权判据在 WorkspaceGuard.checkPtc（受 [tools.ptc].require_auth 控制）。
//
// 实现全在 ptc_operations.go；这里只管声明与可用性判据。
//
// 每个 Build 返回的都包了一层 t.traced(...)：调用埋点（yagent.ptc.tool_calls_total）只写在
// 那一处，六个工具不可能漏掉某一个 —— 逐个方法里写 defer 的漏网之鱼在数据里看不出来。
func init() {
	toolspec.MustRegister(toolspec.Spec{
		Name:      "ptc_help",
		Effect:    toolspec.EffectPtc,
		Frequency: toolspec.Hot,
		Callers:   toolspec.CallerDirect,
		Brief:     "ptc.pyi 类型存根 / 单工具 schema / 脚本列表",
		Available: ptcAvailable,
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			t, err := newPTCTools(d)
			if err != nil {
				return nil, err
			}
			return t.traced("ptc_help", t.help), nil
		},
	})

	toolspec.MustRegister(toolspec.Spec{
		Name:      "ptc_write",
		Effect:    toolspec.EffectPtc,
		Frequency: toolspec.Hot,
		Mutates:   true,
		Serial:    true,
		Callers:   toolspec.CallerDirect,
		Brief:     "创建 PTC 脚本（已存在且不覆盖则拒绝）",
		Available: ptcAvailable,
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			t, err := newPTCTools(d)
			if err != nil {
				return nil, err
			}
			return t.traced("ptc_write", t.write), nil
		},
	})

	toolspec.MustRegister(toolspec.Spec{
		Name:      "ptc_edit",
		Effect:    toolspec.EffectPtc,
		Frequency: toolspec.Hot,
		Mutates:   true,
		Serial:    true,
		Callers:   toolspec.CallerDirect,
		Brief:     "按唯一命中的 find/replace 原子批量改脚本",
		Available: ptcAvailable,
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			t, err := newPTCTools(d)
			if err != nil {
				return nil, err
			}
			return t.traced("ptc_edit", t.edit), nil
		},
	})

	toolspec.MustRegister(toolspec.Spec{
		Name:      "ptc_read",
		Effect:    toolspec.EffectPtc,
		Frequency: toolspec.Hot,
		Callers:   toolspec.CallerDirect,
		Brief:     "按行号读脚本正文与 sha256",
		Available: ptcAvailable,
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			t, err := newPTCTools(d)
			if err != nil {
				return nil, err
			}
			return t.traced("ptc_read", t.read), nil
		},
	})

	toolspec.MustRegister(toolspec.Spec{
		Name:      "ptc_check",
		Effect:    toolspec.EffectPtc,
		Frequency: toolspec.Hot,
		Callers:   toolspec.CallerDirect,
		Brief:     "静态校验脚本（不执行），返回诊断",
		Available: ptcAvailable,
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			t, err := newPTCTools(d)
			if err != nil {
				return nil, err
			}
			return t.traced("ptc_check", t.check), nil
		},
	})

	toolspec.MustRegister(toolspec.Spec{
		Name:      "ptc_run",
		Effect:    toolspec.EffectPtc,
		Frequency: toolspec.Hot,
		Mutates:   true,
		Serial:    true,
		NeedsAuth: true,
		Callers:   toolspec.CallerDirect,
		Brief:     "在子进程里执行 PTC 脚本并汇总 emit 结果",
		Available: ptcAvailable,
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			t, err := newPTCTools(d)
			if err != nil {
				return nil, err
			}
			return t.traced("ptc_run", t.run), nil
		},
	})
}

// ptcAvailable 是六个 ptc_* 共用的可用性判据（设计稿 §13）：
//
//	端口已装配（= 宿主侧 Surface 实现了 PTCPort 且 [tools.ptc] enabled 打开了）
//	→ 脚本根通过逐级加固校验（ptc.Available：缺失时按 0700 建，符号链接/他人 owner/权限过宽都拒）
//	→ 解释器真的能在 PATH 上找到。
//
// 三条缺一条，六个工具就一起退出工具面并进 Surface.Skipped。
// 注册一个必然失败的工具比不注册更糟：模型会反复重试它，而失败原因又在工具面之外。
func ptcAvailable(d *toolspec.Deps) (bool, string) {
	if d.PTC == nil {
		return false, "PTC 未启用（[tools.ptc] enabled = false）"
	}
	if err := ptc.Available(); err != nil {
		return false, "PTC 脚本根不可用: " + err.Error()
	}
	py := config.GlobalPTC().Python
	if _, err := exec.LookPath(py); err != nil {
		return false, fmt.Sprintf("PTC 解释器不可用（%s）: %v", py, err)
	}
	return true, ""
}
