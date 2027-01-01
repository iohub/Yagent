package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"yagent/internal/mcp"
)

type stubToolCaller struct {
	alive bool
	text  string
	err   error
}

func (s stubToolCaller) IsAlive() bool { return s.alive }

func (s stubToolCaller) CallTool(_ context.Context, _ string, _ map[string]interface{}) (*mcp.ToolCallResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &mcp.ToolCallResult{Content: []mcp.ToolContent{{Type: "text", Text: s.text}}}, nil
}

func indexBuildingCaller() stubToolCaller {
	return stubToolCaller{alive: true, err: fmt.Errorf("%w: %s", mcp.ErrIndexBuilding, mcp.IndexBuildingMessage)}
}

func indexBuildingTool() *RepoOperationsTool {
	return &RepoOperationsTool{mcpClient: indexBuildingCaller()}
}

func TestRepoOperationsTool_IndexBuildingReturnsNotice(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		call func(*RepoOperationsTool) (interface{}, error)
	}{
		{"semantic_search", func(tool *RepoOperationsTool) (interface{}, error) {
			return tool.ExecuteSemanticSearch(ctx, map[string]interface{}{"query": "找一下握手重试"})
		}},
		{"query_code_skeleton", func(tool *RepoOperationsTool) (interface{}, error) {
			return tool.ExecuteQueryCodeSkeleton(ctx, map[string]interface{}{"filepaths": []interface{}{"internal/mcp/client.go"}})
		}},
		{"query_code_snippet", func(tool *RepoOperationsTool) (interface{}, error) {
			return tool.ExecuteQueryCodeSnippet(ctx, map[string]interface{}{"filepath": "", "function_name": "handshake"})
		}},
		{"find_function_caller", func(tool *RepoOperationsTool) (interface{}, error) {
			return tool.ExecuteFindFunctionCallers(ctx, map[string]interface{}{"function_name": "handshake"})
		}},
		{"find_function_callee", func(tool *RepoOperationsTool) (interface{}, error) {
			return tool.ExecuteFindFunctionCallees(ctx, map[string]interface{}{"function_name": "handshake"})
		}},
		{"query_call_graph", func(tool *RepoOperationsTool) (interface{}, error) {
			return tool.ExecuteCallGraph(ctx, map[string]interface{}{"function_name": "handshake"})
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := tc.call(indexBuildingTool())
			if err != nil {
				t.Fatalf("err = %v, want nil（索引构建中要降级成空结果+notice，不是 Go error）", err)
			}
			if result == nil {
				t.Fatal("结果 = nil, want 与成功路径同形的空结果")
			}
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatalf("序列化结果: %v", err)
			}
			text := string(raw)
			if !strings.Contains(text, mcp.IndexBuildingMessage) {
				t.Errorf("回执里没有可操作提示（模型会以为只是查不到）: %s", text)
			}
			if !strings.Contains(text, `"notice"`) {
				t.Errorf("回执缺少 notice 字段，提示只能靠猜: %s", text)
			}
			if strings.Contains(text, "无法解析") {
				t.Errorf("又把提示当数据解析了: %s", text)
			}
		})
	}
}

func TestRepoOperationsTool_IndexBuildingEmptyResultsAreArrays(t *testing.T) {
	ctx := context.Background()
	tool := indexBuildingTool()

	semantic, err := tool.ExecuteSemanticSearch(ctx, map[string]interface{}{"query": "q"})
	if err != nil {
		t.Fatalf("ExecuteSemanticSearch: %v", err)
	}
	if text := marshal(t, semantic); !strings.Contains(text, `"hits":[]`) || !strings.Contains(text, `"count":0`) {
		t.Errorf("语义搜索空结果 = %s, want hits 为 [] 且 count 为 0", text)
	}

	callers, err := tool.ExecuteFindFunctionCallers(ctx, map[string]interface{}{"function_name": "F"})
	if err != nil {
		t.Fatalf("ExecuteFindFunctionCallers: %v", err)
	}
	if text := marshal(t, callers); !strings.Contains(text, `"callers":[]`) {
		t.Errorf("callers 空结果 = %s, want []", text)
	}

	callees, err := tool.ExecuteFindFunctionCallees(ctx, map[string]interface{}{"function_name": "F"})
	if err != nil {
		t.Fatalf("ExecuteFindFunctionCallees: %v", err)
	}
	if text := marshal(t, callees); !strings.Contains(text, `"callees":[]`) {
		t.Errorf("callees 空结果 = %s, want []", text)
	}

	graph, err := tool.ExecuteCallGraph(ctx, map[string]interface{}{"function_name": "F"})
	if err != nil {
		t.Fatalf("ExecuteCallGraph: %v", err)
	}
	if text := marshal(t, graph); !strings.Contains(text, `"result":{"root"`) {
		t.Errorf("调用图空结果 = %s, want result 是非 null 的零值结构（下游少一个分支）", text)
	}
}

func TestRepoOperationsTool_IndexBuildingKeepsSentinel(t *testing.T) {
	tool := indexBuildingTool()
	_, err := tool.callMCPTool(context.Background(), "codeseek_search", nil)
	if !errors.Is(err, mcp.ErrIndexBuilding) {
		t.Fatalf("err = %v, want errors.Is(err, mcp.ErrIndexBuilding)", err)
	}
}

func TestNewRepoOperationsToolNilClientStaysUnconfigured(t *testing.T) {
	tool := NewRepoOperationsTool(nil, "/tmp", 0)
	if tool.mcpClient != nil {
		t.Fatal("nil 的 *mcp.MCPClient 装进 interface 之后不再等于 nil")
	}
	_, err := tool.ExecuteSemanticSearch(context.Background(), map[string]interface{}{"query": "q"})
	if err == nil || !strings.Contains(err.Error(), "未配置") {
		t.Errorf("err = %v, want 点名 codeseek 未配置（而不是空指针 panic）", err)
	}
}

func TestRepoOperationsParsersIncludeRawExcerpt(t *testing.T) {
	raw := strings.Repeat("这不是 JSON ", 40) + "\n" + strings.Repeat("x", 400)

	cases := []struct {
		name  string
		parse func(string) error
		want  string
	}{
		{"parseSearchResult", func(s string) error { _, err := parseSearchResult(s); return err }, "无法解析搜索结果"},
		{"parseCallResult", func(s string) error { _, err := parseCallResult(s); return err }, "无法解析调用关系结果"},
		{"parseCallGraphResult", func(s string) error { _, err := parseCallGraphResult(s); return err }, "无法解析调用图结果"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.parse(raw)
			if err == nil {
				t.Fatal("喂了非 JSON 却解析成功")
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.want) {
				t.Errorf("err = %q, want 保留 %q（日志里靠它 grep）", msg, tc.want)
			}
			if !strings.Contains(msg, "原始回执前 200 字符") {
				t.Errorf("err = %q, want 点名片段来源", msg)
			}
			if !strings.Contains(msg, "这不是 JSON") {
				t.Errorf("err = %q, want 带上原始回执开头", msg)
			}
			if strings.Contains(msg, "\n") {
				t.Error("错误信息里还有换行：多行原始回执会把日志撑成一大片")
			}
			if n := len([]rune(msg)); n > 400 {
				t.Errorf("错误信息 %d 字符，want 只带 200 字符片段", n)
			}
		})
	}
}

func TestRepoOperationsTool_ParseFailureStillFails(t *testing.T) {
	tool := &RepoOperationsTool{mcpClient: stubToolCaller{alive: true, text: "这不是 JSON"}}
	_, err := tool.ExecuteSemanticSearch(context.Background(), map[string]interface{}{"query": "q"})
	if err == nil {
		t.Fatal("回执不是 JSON，语义搜索却成功了")
	}
	if !strings.Contains(err.Error(), "无法解析搜索结果") {
		t.Errorf("err = %v, want 指向解析失败", err)
	}
}

func marshal(t *testing.T, v interface{}) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化: %v", err)
	}
	return string(raw)
}
