package toolspec

import (
	"strings"
	"testing"
)

func TestQueries_FailSafeForUnregisteredNames(t *testing.T) {
	installRegistry(t, baseSpec("read_file"))

	const ghost = "definitely_not_registered"
	if IsReadOnly(ghost) {
		t.Error("IsReadOnly(未注册) = true, want false（默认可并发会把未知工具塞进并行批）")
	}
	if IsSerial(ghost) {
		t.Error("IsSerial(未注册) = true, want false")
	}
	if IsInteractive(ghost) {
		t.Error("IsInteractive(未注册) = true, want false")
	}
	if NeedsAuth(ghost) {
		t.Error("NeedsAuth(未注册) = true, want false")
	}
	if got := PathParams(ghost); got != nil {
		t.Errorf("PathParams(未注册) = %v, want nil", got)
	}
	if EffectOf(ghost) != 0 {
		t.Errorf("EffectOf(未注册) = %v, want 0", EffectOf(ghost))
	}
	if got := TruncationPriority(ghost); got != 1 {
		t.Errorf("TruncationPriority(未注册) = %d, want 1（与历史 toolTruncationPriority 的 default 分支一致）", got)
	}
	if IsCompactDisplay(ghost) {
		t.Error("IsCompactDisplay(未注册) = true, want false（默认展开正文）")
	}
	if ModelSlot(ghost) != "" {
		t.Errorf("ModelSlot(未注册) = %q, want 空串（沿用所属 Agent 引擎）", ModelSlot(ghost))
	}
	if Brief(ghost) != "" {
		t.Errorf("Brief(未注册) = %q, want 空串", Brief(ghost))
	}
}

func TestQueries_ReflectRegisteredSpecs(t *testing.T) {
	writable := baseSpec("create_file")
	writable.Effect = EffectFSWrite
	writable.Mutates = true
	writable.NeedsAuth = true
	writable.PathParams = []string{"target_file", "content"}
	writable.Trunc = TruncFirst
	writable.Display = DisplayCompact
	writable.ModelSlot = "create_file"
	writable.Brief = "新建文件"
	writable.Frequency = Cold

	interactive := baseSpec("ask_user_for_help")
	interactive.Effect = EffectFlow
	interactive.BlocksOnUser = true
	interactive.Serial = true
	interactive.Frequency = Hot

	protected := baseSpec("deepthinking")
	protected.Effect = EffectCogDeep
	protected.Trunc = TruncProtected

	installRegistry(t, writable, interactive, protected)

	if IsReadOnly("create_file") {
		t.Error("IsReadOnly(create_file) = true, want false（Mutates）")
	}
	if got := TruncationPriority("create_file"); got != 0 {
		t.Errorf("TruncationPriority(create_file) = %d, want 0（TruncFirst）", got)
	}
	if !IsCompactDisplay("create_file") {
		t.Error("IsCompactDisplay(create_file) = false, want true")
	}
	if got := ModelSlot("create_file"); got != "create_file" {
		t.Errorf("ModelSlot(create_file) = %q, want create_file", got)
	}
	if got := strings.Join(PathParams("create_file"), ","); got != "target_file,content" {
		t.Errorf("PathParams(create_file) = %v, want [target_file content]", got)
	}
	if EffectOf("create_file") != EffectFSWrite {
		t.Errorf("EffectOf(create_file) = %v, want fs_write", EffectOf("create_file"))
	}
	if Brief("create_file") != "新建文件" {
		t.Errorf("Brief(create_file) = %q, want 新建文件", Brief("create_file"))
	}

	if !IsInteractive("ask_user_for_help") {
		t.Error("IsInteractive(ask_user_for_help) = false, want true（必须豁免工具级超时）")
	}
	if !IsSerial("ask_user_for_help") {
		t.Error("IsSerial(ask_user_for_help) = false, want true")
	}
	if IsReadOnly("ask_user_for_help") {
		t.Error("IsReadOnly(ask_user_for_help) = true, want false（Serial）")
	}

	if got := TruncationPriority("deepthinking"); got != -1 {
		t.Errorf("TruncationPriority(deepthinking) = %d, want -1（受保护，永不截断）", got)
	}
	if IsReadOnly("deepthinking") != true {
		t.Error("IsReadOnly(deepthinking) = false, want true（认知工具可并行）")
	}
}

func TestDerivedMetadataIsInternallyConsistent(t *testing.T) {
	combos := []struct {
		name    string
		mutates bool
		serial  bool
		want    bool
	}{
		{"neither", false, false, true},
		{"mutates", true, false, false},
		{"serial", false, true, false},
		{"both", true, true, false},
	}
	for _, c := range combos {
		c := c
		t.Run(c.name, func(t *testing.T) {
			s := baseSpec("read_file")
			s.Mutates = c.mutates
			s.Serial = c.serial
			if got := s.IsReadOnly(); got != c.want {
				t.Errorf("IsReadOnly() = %v, want %v (Mutates=%v Serial=%v)", got, c.want, c.mutates, c.serial)
			}
		})
	}
}
