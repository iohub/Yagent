package agents

import (
	"os"
	"strings"
	"testing"
)

func TestTerminationDecisionIsNotInlinedInLoops(t *testing.T) {
	forbidden := []string{
		`== "agent_exit"`,
		`!= "agent_exit"`,
		`== toolspec.ExitToolName`,
		`!= toolspec.ExitToolName`,
		`case "agent_exit"`,
	}
	for _, f := range []struct {
		path string
		want string
	}{
		{"executor.go", "exitpolicy.TerminateOnAgentExit"},
		{"director/planner_delegate.go", "exitpolicy.Terminate"},
		{"director/planner_run.go", ""},
	} {
		src, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatalf("读取 %s 失败，终止判据闸门无法生效（文件改名/搬走请同步本用例）: %v", f.path, err)
		}
		text := string(src)
		for _, bad := range forbidden {
			if strings.Contains(text, bad) {
				t.Errorf("%s 里出现内联的收尾工具名比较 %q：终止判据必须走 exitpolicy，"+
					"不要在两个循环里各写一份（两份同形实现必有一边漂走，见 internal/agents/AGENTS.md 硬约束 2）",
					f.path, bad)
			}
		}
		if f.want != "" && !strings.Contains(text, f.want) {
			t.Errorf("%s 没有调用 %s：终止判据的单源实现被绕开了", f.path, f.want)
		}
	}
}
