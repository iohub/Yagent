package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// 移除登记表必须能响。这里守三件事：
// ① 表里每条键都有一个能触发它的夹具（否则"删掉的键会被点名"只是句承诺）；
// ② 那些夹具确实出现在报告里；
// ③ 合法键永远不会被误报（拿两份模板当反例）。
//
// 判据是 toml.MetaData.Undecoded()，而生产路径解码的是 rawConfig（raw.go），
// 所以夹具也解到 &rawConfig{} —— 解到 &Config{} 会拿旧字段名当 schema，判据就不是真的。

// TestRemovedKeysAreNamed 逐条验证登记表与夹具互为镜像。
func TestRemovedKeysAreNamed(t *testing.T) {
	fixtures := map[string]string{
		// ── 更早已删除的键 ────────────────────────────────────────────────
		"app.enable_streaming":                       "[app]\nenable_streaming = true\n",
		"keywords.default_path":                      "[keywords]\ndefault_path = \"x\"\n",
		"keywords.hot_reload":                        "[keywords]\nhot_reload = true\n",
		"keywords.dict":                              "[[keywords.dict]]\nname = \"custom\"\n",
		"keywords.disable_completion":                "[keywords]\ndisable_completion = true\n",
		"agent.meta_max_steps":                       "[agent]\nmeta_max_steps = 5\n",
		"enhanced_commander.max_delegation_depth":    "[enhanced_commander]\nmax_delegation_depth = 3\n",
		"git_checkpoint.auto_checkpoint":             "[git_checkpoint]\nauto_checkpoint = true\n",
		"git_checkpoint.checkpoint_interval":         "[git_checkpoint]\ncheckpoint_interval = 2\n",
		"git_checkpoint.max_checkpoints":             "[git_checkpoint]\nmax_checkpoints = 9\n",
		"tools.deferred.hot":                         "[tools.deferred]\nhot = [\"run_bash\"]\n",
		"tools.deferred.cold":                        "[tools.deferred]\ncold = [\"print_dir_tree\"]\n",
		"browser.enable_skills":                      "[browser]\nenable_skills = true\n",
		"codeseek.knowledge":                         "[codeseek.knowledge]\nenabled = false\ninjection_max_tokens = 1\n",
		"tui.keybindings.command.toggle_token_panel": "[tui.keybindings.command]\ntoggle_token_panel = \"alt+t\"\n",

		// ── 整段搬家 / 整段删除 ──────────────────────────────────────────
		"global":             "[global.llm]\nuse_provider = \"x\"\n",
		"agents":             "[agents.llm.director]\nuse_provider = \"x\"\n",
		"tools.llm":          "[tools.llm.thinking]\nuse_provider = \"x\"\n",
		"routing":            "[routing]\nmode = \"auto\"\n",
		"codeseek":           "[codeseek]\nbinary_path = \"\"\n",
		"artifact":           "[artifact]\nread_max_tokens = 1\n",
		"task_timeout":       "task_timeout = \"30m\"\n",
		"enhanced_commander": "[enhanced_commander]\nenable_context_compression = true\n",

		// ── [llm] 里被删掉的韧性键 ────────────────────────────────────────
		"llm":                               "[llm]\ntimeout_ms = 1000\n",
		"llm.step_retries":                  "[llm]\nstep_retries = 1\n",
		"llm.circuit_breaker_threshold":     "[llm]\ncircuit_breaker_threshold = 3\n",
		"llm.circuit_breaker_reset_timeout": "[llm]\ncircuit_breaker_reset_timeout = \"60s\"\n",
		"llm.enable_fallback":               "[llm]\nenable_fallback = true\n",
		"llm.fallback_max_retries":          "[llm]\nfallback_max_retries = 2\n",
		"llm.first_byte_timeout":            "[llm]\nfirst_byte_timeout = \"60s\"\n",
		"llm.retry_attempt_timeout":         "[llm]\nretry_attempt_timeout = \"2m\"\n",
		"llm.providers":                     "[llm.providers.x]\nfoo = 1\n",
		"llm.codeseek":                      "[llm.codeseek]\nmcp_args = [\"--stdio\"]\n",

		// ── [agent] 里被删掉的键 ─────────────────────────────────────────
		"agent.full_yolo_mode":           "[agent]\nfull_yolo_mode = true\n",
		"agent.director_max_steps":       "[agent]\ndirector_max_steps = 100\n",
		"agent.coding_max_steps":         "[agent]\ncoding_max_steps = 150\n",
		"agent.repo_max_steps":           "[agent]\nrepo_max_steps = 50\n",
		"agent.chat_max_steps":           "[agent]\nchat_max_steps = 50\n",
		"agent.devops_max_steps":         "[agent]\ndevops_max_steps = 50\n",
		"agent.browser_max_steps":        "[agent]\nbrowser_max_steps = 200\n",
		"agent.delegate_idle_timeout":    "[agent]\ndelegate_idle_timeout = \"15m\"\n",
		"agent.delegate_queue_timeout":   "[agent]\ndelegate_queue_timeout = \"10m\"\n",
		"agent.max_exit_payload_bytes":   "[agent]\nmax_exit_payload_bytes = 32768\n",
		"agent.max_delegations_per_turn": "[agent]\nmax_delegations_per_turn = 5\n",

		// ── 改名 / 反义 ──────────────────────────────────────────────────
		"tools.deferred.disable": "[tools.deferred]\ndisable = true\n",
		"tools.ptc.enabled":      "[tools.ptc]\nenabled = true\n",
		"browser.enabled":        "[browser]\nenabled = true\n",
		"git_checkpoint.enabled": "[git_checkpoint]\nenabled = true\n",

		// ── 仍存在但被删掉大部分键的段（父表覆盖）────────────────────────
		"tools.deferred": "[tools.deferred]\nbudget = 1000\n",
		"tools.ptc":      "[tools.ptc]\nrequire_auth = false\n",
		"browser":        "[browser]\ncdp_timeout = \"5s\"\n",
		"blackboard":     "[blackboard]\nttl = \"1h\"\n",
		"resume":         "[resume]\nreplay_token_budget = 1\n",
		"blueprint":      "[blueprint]\nexport_path = \"x\"\n",
		"skills":         "[skills]\ninject_into = [\"director\"]\n",
		"plasma":         "[plasma]\nmax_loaded_agents = 3\n",
		"mcp":            "[mcp]\nstartup_timeout = \"30s\"\n",
		"git_checkpoint": "[git_checkpoint]\ncheckpoint_tag_prefix = \"checkpoint/coding\"\n",
		"compression":    "[compression]\nenable_context_compression = true\n",
	}

	for path := range fixtures {
		if _, ok := removedKeyHints[path]; !ok {
			t.Errorf("夹具 %q 不在移除登记表里（要么补表，要么删夹具）", path)
		}
	}
	for path := range removedKeyHints {
		if _, ok := fixtures[path]; !ok {
			t.Errorf("移除登记表里的 %q 没有能触发它的夹具 —— 这条承诺没人验证", path)
		}
	}

	for path, body := range fixtures {
		path, body := path, body
		t.Run(strings.ReplaceAll(path, ".", "_"), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			// 解到 rawConfig：这是生产路径真正解码的结构（raw.go）。
			md, err := toml.DecodeFile(file, &rawConfig{})
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			report := strings.Join(removedKeyReports(md), "\n")
			if !strings.Contains(report, path) {
				t.Errorf("报告没点名 %q：\n%s", path, report)
			}
		})
	}
}

// provider 段里的死键按第四段（键名）匹配，因为 provider 名是用户自定义的。
func TestRemovedProviderKeysAreNamed(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.toml")
	body := `[llm]
use_provider = "main"

[llm.providers.main]
model = "m"
api_base_url = "https://x/v1"
api_key = "k"

[llm.providers.bedrock]
model = "m"
api_base_url = "https://x/v1"
api_key = "k"
aws_region = "us-west-2"
aws_profile = "p"
model_provider = "anthropic"
context_window = 200000
`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	md, err := toml.DecodeFile(file, &rawConfig{})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	report := strings.Join(removedKeyReports(md), "\n")
	for _, key := range []string{"aws_region", "aws_profile", "model_provider", "context_window"} {
		if !strings.Contains(report, "providers.bedrock."+key) {
			t.Errorf("报告没点名 %s：\n%s", key, report)
		}
	}

	// Bedrock 的名字不再豁免必填项：缺 api_key 必须直接失败。
	broken := filepath.Join(t.TempDir(), "broken.toml")
	if err := os.WriteFile(broken, []byte(`[llm]
use_provider = "bedrock"

[llm.providers.bedrock]
model = "anthropic.claude-v2"
`), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := LoadFromFile(broken); err == nil {
		t.Error("不带 api_key 的 bedrock 配置通过了校验 —— 豁免没删干净")
	}
}

// 两份模板不能出现在移除报告里：误报会让每次启动都刷一条"你有已删除的键"。
func TestTemplatesTriggerNoRemovedKeyWarnings(t *testing.T) {
	embedded := filepath.Join(t.TempDir(), "config.toml")
	if _, err := EnsureConfigExists(embedded); err != nil {
		t.Fatalf("EnsureConfigExists: %v", err)
	}
	for _, path := range []string{embedded, filepath.Join("..", "..", "config", "config.toml")} {
		if _, err := os.Stat(path); err != nil {
			t.Logf("跳过 %s（%v）", path, err)
			continue
		}
		md, err := toml.DecodeFile(path, &rawConfig{})
		if err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if lines := removedKeyReports(md); len(lines) > 0 {
			t.Errorf("%s 触发了移除告警：%s", path, strings.Join(lines, "; "))
		}
	}
}
