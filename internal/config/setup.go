// This file serves the first-run onboarding (docs/config-trim-onboarding-design.md):
// hand-writing config.toml is unfriendly - a provider block needs three sections stitched together, the key has to go
// onboarding page needs: write a provider / write the first-run answers / decide whether this machine needs onboarding.
package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// ProviderDraft is the complete set of values for one provider on the onboarding page.
// APIKey and APIKeyEnv are mutually exclusive: giving a variable name stops plain text from being written, and WriteProvider deletes the other line.
type ProviderDraft struct {
	Name            string // [global.llm.providers.<Name>]
	Model           string
	APIBaseURL      string
	APIKey          string
	APIKeyEnv       string
	APIFormat       string // "" | "openai" | "anthropic"
	ReasoningEffort string // "" = do not emit this field
	MaxTokens       int    // <=0 = not written
	ContextWindow   int    // <=0 = not written (the TUI context bar disappears with it)
	Temperature     float64
}

// providerNameRe limits names that can safely be spliced into a TOML table header.
// A dot or a quote in the table name creates nested tables or a malformed file - an error of the "next start cannot load it" class.
var providerNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// IsValidProviderName validates a provider name.
func IsValidProviderName(name string) error {
	if name == "" {
		return fmt.Errorf("config: provider name is empty")
	}
	if !providerNameRe.MatchString(name) {
		return fmt.Errorf("config: provider name %q must be 1-64 chars of A-Z a-z 0-9 _ -", name)
	}
	return nil
}

// WriteProvider writes (or overwrites) one provider block.
// Each key goes through SetKeyInSection's text-level replacement, so comments and line order outside the block are untouched;
// the cost is one read plus atomic write per key (one provider save = 7 renames).
// A new block is appended to the end of the file in field declaration order.
func WriteProvider(path string, d ProviderDraft) error {
	if err := IsValidProviderName(d.Name); err != nil {
		return err
	}
	if strings.TrimSpace(d.Model) == "" {
		return fmt.Errorf("config: provider %q has no model", d.Name)
	}
	if strings.TrimSpace(d.APIBaseURL) == "" && d.APIKeyEnv == "" && d.APIKey == "" {
		return fmt.Errorf("config: provider %q needs api_base_url plus a key (or api_key_env)", d.Name)
	}

	section := "llm.providers." + d.Name
	kv := map[string]string{
		"model":        tomlBasicString(d.Model),
		"api_base_url": tomlBasicString(d.APIBaseURL),
	}
	if d.APIKeyEnv != "" {
		kv["api_key_env"] = tomlBasicString(d.APIKeyEnv)
	} else {
		kv["api_key"] = tomlBasicString(d.APIKey)
	}
	if d.APIFormat != "" && !strings.EqualFold(d.APIFormat, "openai") {
		kv["api_format"] = tomlBasicString(strings.ToLower(d.APIFormat))
	}
	if d.ReasoningEffort != "" {
		kv["reasoning_effort"] = tomlBasicString(d.ReasoningEffort)
	}
	if d.MaxTokens > 0 {
		kv["max_tokens"] = strconv.Itoa(d.MaxTokens)
	}
	// context_window has been removed from the schema (the context window comes from the model catalog): saving a provider
	// also deletes it from the file, see the drop table below.
	// temperature 0 is treated as "not configured" (a bare float64 cannot tell 0.0 from absent, and sending an explicit
	// temperature:0 would push server sampling into greedy decoding), so that line is not written when it is 0.
	if d.Temperature > 0 {
		kv["temperature"] = strconv.FormatFloat(d.Temperature, 'g', -1, 64)
	}

	// Declaration order: a map is unordered, so a fixed order is given here to keep a new block's line order predictable.
	for _, key := range providerKeyOrder(kv) {
		if err := SetKeyInSection(path, section, key, kv[key]); err != nil {
			return fmt.Errorf("config: write provider %q: %w", d.Name, err)
		}
	}

	// Mutual exclusion and "take back the default" both require an explicit delete, otherwise the old plaintext key would
	// remain in the file as a line that no longer has any effect.
	//
	// temperature is not in this table: it is not a field the form manages, and WriteProvider only writes it when
	// draft.Temperature > 0, leaving the file's line alone otherwise.
	// "the caller said nothing = inherit" is the only safe default here - the reverse (delete the line when it is 0) would
	// plant a "one save wipes a user setting" landmine for every new editable field.
	drop := map[string]bool{
		"api_key":          d.APIKeyEnv != "",
		"api_key_env":      d.APIKeyEnv == "",
		"api_format":       d.APIFormat == "" || strings.EqualFold(d.APIFormat, "openai"),
		"reasoning_effort": d.ReasoningEffort == "",
		"max_tokens":       d.MaxTokens <= 0,
		"context_window":   true, // already removed from the schema: saving cleans up the leftover old key
	}
	for _, key := range providerKeyOrder(drop) {
		if !drop[key] {
			continue
		}
		if err := RemoveKeyInSection(path, section, key); err != nil {
			return fmt.Errorf("config: write provider %q: remove %s: %w", d.Name, key, err)
		}
	}
	return nil
}

// providerKeyOrder gives map iteration a definite order (the same input writes a byte-identical file twice).
func providerKeyOrder[T any](m map[string]T) []string {
	order := []string{
		"model", "api_base_url", "api_key", "api_key_env", "api_format",
		"reasoning_effort", "max_tokens", "context_window", "temperature",
	}
	out := make([]string, 0, len(m))
	seen := map[string]bool{}
	for _, k := range order {
		if _, ok := m[k]; ok {
			out = append(out, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// DeleteProvider deletes a provider block. It refuses while any use_provider / fallback_providers still references it -
// leaving a file that fails on load is worse than refusing one delete.
func DeleteProvider(path, name string) error {
	refs, err := ProviderReferences(path, name)
	if err != nil {
		return err
	}
	if len(refs) > 0 {
		return fmt.Errorf("config: provider %q is still referenced by: %s", name, strings.Join(refs, "; "))
	}
	return RemoveSection(path, "llm.providers."+name)
}

// DecodeRaw decodes the config file into an untyped map. The onboarding page and reference scanning use this rather than
// LoadFromFile: "wanting to delete a broken provider" happens exactly when the config no longer loads.
func DecodeRaw(path string) (map[string]any, error) {
	var raw map[string]any
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		return nil, fmt.Errorf("config: decode %s: %w", path, err)
	}
	return raw, nil
}

// ProviderReferences lists the places in the config file that reference this provider.
func ProviderReferences(path, name string) ([]string, error) {
	raw, err := DecodeRaw(path)
	if err != nil {
		return nil, err
	}
	return ProviderRefs(raw, name), nil
}

// ProviderRefs finds the references in an already decoded map (in words, ready to show the user).
// It is exported because the onboarding page holds the same raw map: the reference rule can only have one
// implementation, and two copies of the same logic eventually disagree (the old complaint in AGENTS.md §11 pitfall 18).
//
// Path strings always use the new schema shape (llm.use_provider / llm.agents.<agent> /
// llm.providers.<name>.fallback_providers): they are shown to the user, and pointing at a section
// that no longer exists sends them looking for a key that is not there.
func ProviderRefs(raw map[string]any, name string) []string {
	var refs []string
	mark := func(where, got string) {
		if got == name {
			refs = append(refs, where)
		}
	}

	mark("llm.use_provider", stringAt(raw, "llm", "use_provider"))

	for _, parent := range []string{"agents", "tools"} {
		if tbl, ok := pathAt(raw, "llm", parent).(map[string]any); ok {
			for sub, v := range tbl {
				if s, ok := v.(string); ok {
					mark("llm."+parent+"."+sub, s)
				} else if entry, ok := v.(map[string]any); ok {
					// also supports the old spelling ([agents.llm.<agent>] use_provider = ... still in the file)
					mark("llm."+parent+"."+sub, stringAt2(entry, "use_provider"))
				}
			}
		}
	}

	if providers, ok := pathAt(raw, "llm", "providers").(map[string]any); ok {
		for pname, v := range providers {
			entry, ok := v.(map[string]any)
			if !ok {
				continue
			}
			for _, fb := range anySlice(entry["fallback_providers"]) {
				switch f := fb.(type) {
				case string:
					if f == name {
						refs = append(refs, "llm.providers."+pname+".fallback_providers")
					}
				case map[string]any:
					if stringAt2(f, "provider") == name {
						refs = append(refs, "llm.providers."+pname+".fallback_providers")
					}
				}
			}
		}
	}
	// Old-schema references count too: deleting a provider still referenced by [global.llm] / [agents.llm.*] /
	// [tools.llm.*] creates a file that fails on load. Those sections disappear the next time they are
	// rewritten, but until then they must keep being blocked.
	mark("global.llm.use_provider", stringAt(raw, "global", "llm", "use_provider"))
	mark("agents.llm.use_provider", stringAt(raw, "agents", "llm", "use_provider"))
	mark("tools.llm.use_provider", stringAt(raw, "tools", "llm", "use_provider"))
	if tbl, ok := pathAt(raw, "agents", "llm").(map[string]any); ok {
		for sub, v := range tbl {
			if entry, ok := v.(map[string]any); ok {
				mark("agents.llm."+sub+".use_provider", stringAt2(entry, "use_provider"))
			}
		}
	}
	if tbl, ok := pathAt(raw, "tools", "llm").(map[string]any); ok {
		for sub, v := range tbl {
			if entry, ok := v.(map[string]any); ok {
				mark("tools.llm."+sub+".use_provider", stringAt2(entry, "use_provider"))
			}
		}
	}
	if providers, ok := pathAt(raw, "global", "llm", "providers").(map[string]any); ok {
		for pname, v := range providers {
			entry, ok := v.(map[string]any)
			if !ok {
				continue
			}
			for _, fb := range anySlice(entry["fallback_providers"]) {
				switch f := fb.(type) {
				case string:
					if f == name {
						refs = append(refs, "global.llm.providers."+pname+".fallback_providers")
					}
				case map[string]any:
					if stringAt2(f, "provider") == name {
						refs = append(refs, "global.llm.providers."+pname+".fallback_providers")
					}
				}
			}
		}
	}
	sort.Strings(refs)
	return refs
}

func pathAt(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		next, ok := cur.(map[string]any)[k]
		if !ok {
			return nil
		}
		cur = next
	}
	return cur
}

func stringAt(m map[string]any, keys ...string) string {
	s, _ := pathAt(m, keys...).(string)
	return s
}

func stringAt2(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func anySlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// FirstRunDraft is what the onboarding page asks besides the provider (decision record D3).
// It covers only the keys that really need a decision on first run; everything else keeps the template default.
type FirstRunDraft struct {
	UseProvider    string        // [global.llm] use_provider
	Lang           string        // [agent] lang; "" = do not inject a language instruction
	YoloMode       bool          // [agent] yolo_mode set to "workspace" (the two old booleans merged into one enum)
	FullYoloMode   bool          // [agent] yolo_mode set to "full"
	RoutingMode    string        // [llm.routing] mode: auto | fixed
	BrowserEnabled bool          // [browser] enable
	LLMTimeout     time.Duration // [llm] timeout; <=0 = not written
}

// WriteFirstRun writes the first-run answers. Each item uses text-level replacement, so comments and unrelated lines are untouched.
func WriteFirstRun(path string, d FirstRunDraft) error {
	if d.UseProvider != "" {
		if err := PersistUseProvider(path, "llm", d.UseProvider); err != nil {
			return err
		}
	}
	if d.RoutingMode != "" {
		if err := PersistRoutingMode(path, d.RoutingMode); err != nil {
			return err
		}
	}
	if d.Lang != "" {
		if err := SetKeyInSection(path, "agent", "lang", tomlBasicString(d.Lang)); err != nil {
			return err
		}
	}
	// The two old booleans merge into the [agent] yolo_mode enum: off | workspace | full.
	if err := SetKeyInSection(path, "agent", "yolo_mode", tomlBasicString(yoloModeEnum(d.YoloMode, d.FullYoloMode))); err != nil {
		return err
	}
	if err := SetKeyInSection(path, "browser", "enable", strconv.FormatBool(d.BrowserEnabled)); err != nil {
		return err
	}
	if d.LLMTimeout > 0 {
		if err := PersistLLMTimeout(path, d.LLMTimeout); err != nil {
			return err
		}
	}
	return nil
}

// yoloModeEnum folds the two booleans (yolo_mode, full_yolo_mode) into the [agent] yolo_mode enum value:
// off -> off; workspace -> workspace; full -> full (full implies workspace).
func yoloModeEnum(yolo, full bool) string {
	switch {
	case full:
		return "full"
	case yolo:
		return "workspace"
	default:
		return "off"
	}
}

// placeholderAPIKeys are the placeholder keys that appear in the template and the docs.
// The check must match exactly these strings rather than use a length heuristic: a real key can be short, and a false positive locks a working user out.
var placeholderAPIKeys = map[string]bool{
	"":                true,
	"your-key":        true,
	"sk-your-key":     true,
	"your_api_key":    true,
	"api_key":         true,
	"changeme":        true,
	"replace_me":      true,
	"REPLACE_ME":      true,
	"sk-ant-your-key": true,
	"dummy-key":       true,
}

// IsPlaceholderKey reports whether this value is still "not filled in".
// The template ships api_key = "your-key" and validate() only checks for emptiness - so a fresh machine passes
// validation and the TUI starts normally, until the first submitted task blows up in the LLM call (and only in the log file).
func IsPlaceholderKey(s string) bool {
	if placeholderAPIKeys[strings.TrimSpace(s)] {
		return true
	}
	t := strings.TrimSpace(s)
	// an all-x/X placeholder ("xxx", "XXXXXXXX")
	if t != "" && strings.Trim(t, "xX") == "" {
		return true
	}
	return strings.HasPrefix(t, "your-")
}

// SetupReason is why onboarding is entered.
type SetupReason int

const (
	// SetupNotNeeded the config looks usable.
	SetupNotNeeded SetupReason = iota
	// SetupFreshInstall the config file was generated on this start.
	SetupFreshInstall
	// SetupPlaceholderKey the effective provider's key is still a placeholder.
	SetupPlaceholderKey
	// SetupBroken loading or validation failed, details in Detail.
	SetupBroken
)

func (r SetupReason) String() string {
	switch r {
	case SetupFreshInstall:
		return "fresh-install"
	case SetupPlaceholderKey:
		return "placeholder-key"
	case SetupBroken:
		return "broken-config"
	default:
		return "none"
	}
}

// NeedsSetup decides whether this start should lead the user into onboarding. The criteria come only from the
// config itself (not written, still a placeholder, unreadable) with no "seen once, do not ask again" marker file -
// that would be a second source of truth that drifts from the config.
//
// Note that fileCreated can only come from EnsureConfigExists: the case "template exists but the key is empty" is
// caught by SetupPlaceholderKey, and the two criteria together cover both ways a fresh machine goes
// (configured on the first start / left alone after generation).
func NeedsSetup(cfg *Config, path string, fileCreated bool, loadErr error) (SetupReason, string) {
	if loadErr != nil {
		return SetupBroken, loadErr.Error()
	}
	if fileCreated {
		return SetupFreshInstall, fmt.Sprintf(
			"first run — %s was just generated; its api_key is still the template placeholder", path)
	}
	if cfg == nil || cfg.Global.LLM == nil {
		return SetupBroken, "no LLM providers configured"
	}
	name := cfg.resolveEffectiveProviderName()
	provider, err := cfg.GetProvider(name)
	if err != nil {
		return SetupBroken, err.Error()
	}
	// A key supplied through the environment is not in the file, so IsPlaceholderKey does not apply; an unset
	// variable already fails validate() and lands in SetupBroken.
	if provider.APIKeyEnv != "" {
		return SetupNotNeeded, ""
	}
	if IsPlaceholderKey(provider.APIKey) {
		return SetupPlaceholderKey, fmt.Sprintf("provider %q still has api_key = %q", name, provider.APIKey)
	}
	return SetupNotNeeded, ""
}

// ConfigDir returns the config directory the onboarding page writes to (~/.yagent/config), for showing "which file".
//
// home resolution always goes through userHome() in active_profile.go: the whole repo may have only one
// os.UserHomeDir call, otherwise some path eventually lands in another home (the TUI panel lists directory A while the CLI writes B).
// The fallback is still the relative "config" (byte-identical to the behaviour before profiles were added).
func ConfigDir() string {
	if home, ok := userHome(); ok {
		return filepath.Join(home, ".yagent", "config")
	}
	return "config"
}
