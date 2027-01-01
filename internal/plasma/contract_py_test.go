package plasma_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/plasma"
)

//
//
//

var pyLiteral = regexp.MustCompile(`(?m)^([A-Z][A-Z0-9_]*)[ \t]*=[ \t]*(?:"([^"]*)"|([0-9]+))[ \t]*$`)

const contractPyPath = "../../plasma/contract.py"

func pyLiterals(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(contractPyPath)
	if err != nil {
		t.Fatalf("读不到 Python 契约镜像 %s：%v（它是 P10 的反漂移闸门的唯一输入）", contractPyPath, err)
	}
	out := make(map[string]string)
	for _, m := range pyLiteral.FindAllStringSubmatch(string(raw), -1) {
		value := m[2]
		if value == "" && m[3] != "" {
			value = m[3]
		}
		if _, dup := out[m[1]]; dup {
			t.Fatalf("plasma/contract.py 里 %s 定义了两次：两处同名常量的表现是后一处静默生效", m[1])
		}
		out[m[1]] = value
	}
	return out
}

func TestPythonContractConstantsMatchGo(t *testing.T) {
	got := pyLiterals(t)

	strWant := map[string]string{
		"FILE_REQ":      plasma.FileReq,
		"FILE_MANIFEST": plasma.FileManifest,
		"FILE_STATE":    plasma.FileState,
		"FILE_DIAG":     plasma.FileDiag,
		"FILE_BUNDLE":   plasma.FileBundle,
		"WORKDIR_PREFIX": func() string {
			w, err := plasma.NewWorkdir(t.TempDir())
			if err != nil {
				t.Fatalf("NewWorkdir: %v", err)
			}
			defer func() { _ = w.Cleanup() }()
			base := filepath.Base(w.Path())
			for i := 0; i < len(base); i++ {
				if base[i] == '-' && i+1 < len(base) {
					return base[:i+1]
				}
			}
			return ""
		}(),
	}
	for key, want := range strWant {
		value, ok := got[key]
		if !ok {
			t.Errorf("plasma/contract.py 缺 %s（要求一行一条 `NAME = \"literal\"`）", key)
			continue
		}
		if value != want {
			t.Errorf("%s = %q，Go 侧是 %q", key, value, want)
		}
	}

	intWant := map[string]int{
		"EXIT_OK":                 plasma.ExitOK,
		"EXIT_FAILED":             plasma.ExitFailed,
		"EXIT_USAGE":              plasma.ExitUsage,
		"EXIT_TIMEOUT":            plasma.ExitTimeout,
		"EXIT_SAMPLING":           plasma.ExitSampling,
		"MANIFEST_SCHEMA_VERSION": plasma.ManifestSchemaVersion,
	}
	for key, want := range intWant {
		value, ok := got[key]
		if !ok {
			t.Errorf("plasma/contract.py 缺 %s（要求一行一条 `NAME = <number>`）", key)
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			t.Errorf("%s = %q 不是整数", key, value)
			continue
		}
		if n != want {
			t.Errorf("%s = %d，Go 侧是 %d", key, n, want)
		}
	}

	reqPattern, ok := got["LLM_REQ_PATTERN"]
	if !ok {
		t.Fatalf("plasma/contract.py 缺 LLM_REQ_PATTERN")
	}
	respPattern, ok := got["LLM_RESP_PATTERN"]
	if !ok {
		t.Fatalf("plasma/contract.py 缺 LLM_RESP_PATTERN")
	}
	w, err := plasma.NewWorkdir(t.TempDir())
	if err != nil {
		t.Fatalf("NewWorkdir: %v", err)
	}
	defer func() { _ = w.Cleanup() }()
	for _, seq := range []int{0, 7, 42, 1234} {
		if want := filepath.Base(w.LLMReq(seq)); fmt.Sprintf(reqPattern, seq) != want {
			t.Errorf("LLM_REQ_PATTERN(%d) = %q，Go 渲染 %q", seq, fmt.Sprintf(reqPattern, seq), want)
		}
		if want := filepath.Base(w.LLMResp(seq)); fmt.Sprintf(respPattern, seq) != want {
			t.Errorf("LLM_RESP_PATTERN(%d) = %q，Go 渲染 %q", seq, fmt.Sprintf(respPattern, seq), want)
		}
	}
}

func TestPythonContractPythonIsStdlibOnly(t *testing.T) {
	stdlib := map[string]bool{
		"argparse": true, "os": true, "sys": true, "json": true, "zipfile": true,
		"difflib": true, "tempfile": true, "unittest": true, "io": true,
		"contextlib": true, "hashlib": true, "typing": true, "re": true,
		"datetime": true,
		"contract": true, "manifest": true, "sampling": true, "state": true,
		"generate": true, "explain": true, "author_fixtures": true, "cli": true,
		"judge": true, "evolve": true,
		"propose": true,
	}
	importLine := regexp.MustCompile(`(?m)^[ \t]*(?:import|from)[ \t]+([A-Za-z_][A-Za-z0-9_]*)`)
	dir := "../../plasma"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读不到 %s：%v", dir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".py" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("读 %s：%v", entry.Name(), err)
		}
		for _, m := range importLine.FindAllStringSubmatch(string(raw), -1) {
			if !stdlib[m[1]] {
				t.Errorf("plasma/%s 引入了非标准库模块 %q（ADR-8：zipapp 必须 stdlib-only）", entry.Name(), m[1])
			}
		}
	}
}

func TestPythonContractSharedSamples(t *testing.T) {
	reqRaw, err := os.ReadFile("../../plasma/testdata/contract/llm_req_000.json")
	if err != nil {
		t.Fatalf("读不到共享请求样例：%v", err)
	}
	var reqShape map[string]json.RawMessage
	if err := json.Unmarshal(reqRaw, &reqShape); err != nil {
		t.Fatalf("请求样例不是合法 JSON：%v", err)
	}
	allowed := map[string]bool{"messages": true, "tools": true, "max_tokens": true, "temperature": true, "reasoning_effort": true}
	for key := range reqShape {
		if !allowed[key] {
			t.Errorf("请求样例出现 Go 结构体没有的键 %q（llmRequestFile 无此字段）", key)
		}
	}
	if _, ok := reqShape["messages"]; !ok {
		t.Error("请求样例缺 messages（Go 侧会对空 messages 直接报错）")
	}

	var resp llm.Response
	respRaw, err := os.ReadFile("../../plasma/testdata/contract/llm_resp_000.json")
	if err != nil {
		t.Fatalf("读不到共享响应样例：%v", err)
	}
	if err := json.Unmarshal(respRaw, &resp); err != nil {
		t.Fatalf("响应样例解不进 llm.Response：%v", err)
	}
	if len(resp.Choices) == 0 {
		t.Fatal("响应样例没有 choices")
	}
	if resp.Choices[0].Content == "" {
		t.Error("响应样例 choices[0].content 为空：Python 侧靠它取模型输出")
	}
	if resp.Choices[0].FinishReason != llm.FinishStop {
		t.Errorf("finish_reason = %q，期望 %q", resp.Choices[0].FinishReason, llm.FinishStop)
	}
	if resp.Usage == nil || resp.Usage.TotalTokens <= 0 {
		t.Errorf("usage.total_tokens = %v，期望 > 0（少了它成本统计那一栏归零）", resp.Usage)
	}
}
