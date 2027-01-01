package agents

//

import (
	"testing"

	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

func TestParallelAdmission_ReadOnlyToolsOnProductionRepoSurface(t *testing.T) {
	s := surfaceFor(toolspec.ProfileRepo, toolspec.ProfileRepo.ProbeDeps(), "Repo")

	for _, name := range []string{"read_file", "search_by_regex", "list_dir", "print_dir_tree"} {
		if _, state := s.Lookup(name); state == tools.StateUnknown {
			t.Fatalf("Repo 画像下 %s 不存在 —— 画像变了，这条测试的前提要先更新", name)
		}
		if !toolCallIsParallelizable(s, name) {
			t.Errorf("%s 在生产 Repo 画像下应可并行 —— 这正是 R1 里被静默关掉的那一类", name)
		}
	}

	for _, name := range []string{"agent_exit", "ask_user_for_help"} {
		if toolCallIsParallelizable(s, name) {
			t.Errorf("%s 不该进并行批次", name)
		}
	}
	if toolCallIsParallelizable(s, "delegate_devops") {
		t.Error("delegate_devops 被判可并行 —— 写类委派必须继续串行")
	}
}

func TestParallelAdmission_WriteToolsStaySerial(t *testing.T) {
	s := surfaceFor(toolspec.ProfileCoding, toolspec.ProfileCoding.ProbeDeps(), "Coding")

	for _, name := range []string{"create_file", "search_replace_in_file", "delete_file", "rename_file", "run_bash"} {
		if _, state := s.Lookup(name); state == tools.StateUnknown {
			t.Fatalf("Coding 画像下 %s 不存在 —— 画像变了，先更新这条测试的前提", name)
		}
		if toolCallIsParallelizable(s, name) {
			t.Errorf("%s 被判可并行 —— 写工具进并行批次就是竞态", name)
		}
	}
	if !toolCallIsParallelizable(s, "read_file") {
		t.Error("Coding 画像下 read_file 应可并行")
	}
}

func TestParallelAdmission_EdgeCases(t *testing.T) {
	s := surfaceFor(toolspec.ProfileChat, toolspec.ProfileChat.ProbeDeps(), "Chat")

	if toolCallIsParallelizable(s, "totally_made_up") {
		t.Error("查不到的名字被判可并行 —— 那会给一个不存在的工具开 goroutine")
	}
	if toolCallIsParallelizable(nil, "read_file") {
		t.Error("没有工具面时不该报可并行")
	}
}
