package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/config"
)

func profilePath(t *testing.T, home, name string) string {
	t.Helper()
	path, err := config.ProfileConfigPath(filepath.Join(home, ".yagent", "config"), name)
	if err != nil {
		t.Fatalf("ProfileConfigPath(%q) unexpected error: %v", name, err)
	}
	return path
}

func seedDefault(t *testing.T) string {
	t.Helper()
	path, err := config.ProfileConfigPath(profileConfigDir(), config.DefaultProfileName)
	if err != nil {
		t.Fatalf("ProfileConfigPath(default) unexpected error: %v", err)
	}
	if _, err := config.EnsureConfigExists(path); err != nil {
		t.Fatalf("EnsureConfigExists(%s) unexpected error: %v", path, err)
	}
	return path
}

func TestProfileCreateCopiesDefault(t *testing.T) {
	home := isolateConfigEnv(t, "", "")
	defaultPath := seedDefault(t)

	var out bytes.Buffer
	if err := runProfileCreate(&out, "work", ""); err != nil {
		t.Fatalf("runProfileCreate(work) unexpected error: %v", err)
	}

	workPath := profilePath(t, home, "work")
	want, err := os.ReadFile(defaultPath)
	if err != nil {
		t.Fatalf("read default profile: %v", err)
	}
	got, err := os.ReadFile(workPath)
	if err != nil {
		t.Fatalf("read created profile: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("created profile differs from default:\n got %d bytes\nwant %d bytes", len(got), len(want))
	}
	st, err := os.Stat(workPath)
	if err != nil {
		t.Fatalf("stat created profile: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("created profile mode = %o, want 600", perm)
	}
	if !strings.Contains(out.String(), `created profile "work"`) {
		t.Errorf("stdout = %q, want a created-profile line", out.String())
	}
}

func TestProfileCreateFromSource(t *testing.T) {
	home := isolateConfigEnv(t, "", "")
	seedDefault(t)

	var out bytes.Buffer
	if err := runProfileCreate(&out, "base", ""); err != nil {
		t.Fatalf("runProfileCreate(base) unexpected error: %v", err)
	}

	basePath := profilePath(t, home, "base")
	if err := os.WriteFile(basePath, []byte("# from base\n"), 0o600); err != nil {
		t.Fatalf("rewrite base profile: %v", err)
	}

	out.Reset()
	if err := runProfileCreate(&out, "team", "base"); err != nil {
		t.Fatalf("runProfileCreate(team, --from base) unexpected error: %v", err)
	}
	got, err := os.ReadFile(profilePath(t, home, "team"))
	if err != nil {
		t.Fatalf("read team profile: %v", err)
	}
	if string(got) != "# from base\n" {
		t.Errorf("team profile = %q, want the bytes of base", got)
	}
	if !strings.Contains(out.String(), `copied from "base"`) {
		t.Errorf("stdout = %q, want it to name the source profile", out.String())
	}
}

func TestProfileCreateFromTemplateWhenNoDefault(t *testing.T) {
	home := isolateConfigEnv(t, "", "")

	var out bytes.Buffer
	if err := runProfileCreate(&out, "work", ""); err != nil {
		t.Fatalf("runProfileCreate(work) unexpected error: %v", err)
	}

	path := profilePath(t, home, "work")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read created profile: %v", err)
	}
	if len(data) == 0 {
		t.Error("created profile is empty, want the embedded template")
	}
	if !bytes.Contains(data, []byte("use_provider")) {
		t.Errorf("created profile does not look like the template (no use_provider key)")
	}
	if !strings.Contains(out.String(), "built-in template") {
		t.Errorf("stdout = %q, want it to say the template was used", out.String())
	}
	if _, statErr := os.Stat(profilePath(t, home, config.DefaultProfileName)); !os.IsNotExist(statErr) {
		t.Errorf("creating a named profile also created default (stat err = %v), want it untouched", statErr)
	}
}

func TestProfileCreateFromDefaultWhenDefaultMissing(t *testing.T) {
	home := isolateConfigEnv(t, "", "")

	var out bytes.Buffer
	if err := runProfileCreate(&out, "copy1", config.DefaultProfileName); err != nil {
		t.Fatalf("runProfileCreate(copy1, --from default) unexpected error: %v", err)
	}

	got, err := os.ReadFile(profilePath(t, home, "copy1"))
	if err != nil {
		t.Fatalf("read created profile: %v", err)
	}
	refPath := filepath.Join(t.TempDir(), "ref.toml")
	if _, err := config.EnsureConfigExists(refPath); err != nil {
		t.Fatalf("EnsureConfigExists(ref) unexpected error: %v", err)
	}
	want, err := os.ReadFile(refPath)
	if err != nil {
		t.Fatalf("read template reference: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("created profile differs from the embedded template (%d vs %d bytes)", len(got), len(want))
	}
	if !strings.Contains(out.String(), "default has not been created yet") {
		t.Errorf("stdout = %q, want it to explain the fallback", out.String())
	}
	if !strings.Contains(out.String(), "built-in template") {
		t.Errorf("stdout = %q, want it to say the template was used", out.String())
	}
	if _, statErr := os.Stat(profilePath(t, home, config.DefaultProfileName)); !os.IsNotExist(statErr) {
		t.Errorf("--from default created default's config.toml (stat err = %v), want it untouched", statErr)
	}
}

func TestProfileCreateFromMissingNamedProfileFails(t *testing.T) {
	home := isolateConfigEnv(t, "", "")

	var out bytes.Buffer
	err := runProfileCreate(&out, "copy2", "work")
	if err == nil {
		t.Fatal("runProfileCreate(copy2, --from work) = nil, want an error")
	}
	if isUsageError(err) {
		t.Errorf("error %v is a usage error, want a plain failure (exit 1): a missing source is not a typo", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want no output on failure", out.String())
	}
	if _, statErr := os.Stat(profilePath(t, home, "copy2")); !os.IsNotExist(statErr) {
		t.Errorf("a failed create still produced a file (stat err = %v)", statErr)
	}
}

func TestProfileCreateRejections(t *testing.T) {
	home := isolateConfigEnv(t, "", "")
	seedDefault(t)

	var out bytes.Buffer
	if err := runProfileCreate(&out, "work", ""); err != nil {
		t.Fatalf("first create should succeed: %v", err)
	}

	cases := []struct {
		name    string
		profile string
		from    string
	}{
		{name: "already exists", profile: "work"},
		{name: "empty name", profile: ""},
		{name: "traversal", profile: "../escape"},
		{name: "reserved name collides with default", profile: "config"},
		{name: "copy onto itself", profile: "copy", from: "copy"},
		{name: "source missing", profile: "other", from: "ghost"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out.Reset()
			err := runProfileCreate(&out, c.profile, c.from)
			if err == nil {
				t.Fatalf("runProfileCreate(%q, from=%q) = nil, want error", c.profile, c.from)
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want no output on failure", out.String())
			}
		})
	}

	if _, err := os.Stat(filepath.Join(home, ".yagent", "escape.toml")); !os.IsNotExist(err) {
		t.Errorf("a rejected name still produced a file: stat err = %v", err)
	}
	if _, err := os.Stat(profilePath(t, home, "work")); err != nil {
		t.Errorf("existing profile was damaged by a rejected create: %v", err)
	}
}

func TestProfileCreateUsageErrorsAreExit2(t *testing.T) {
	isolateConfigEnv(t, "", "")
	seedDefault(t)

	for _, profile := range []string{"", "a/b", "..", "config"} {
		err := runProfileCreate(&bytes.Buffer{}, profile, "")
		if err == nil {
			t.Fatalf("runProfileCreate(%q) = nil, want usage error", profile)
		}
		var ue *usageError
		if !errors.As(err, &ue) {
			t.Errorf("runProfileCreate(%q) error %T = %v, want *usageError (exit 2)", profile, err, err)
		}
	}
}

func executeRootArgs(t *testing.T, args ...string) (error, string) {
	t.Helper()
	var sink bytes.Buffer
	rootCmd.SetOut(&sink)
	rootCmd.SetErr(&sink)
	rootCmd.SetArgs(args)
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})
	err := rootCmd.Execute()
	return err, sink.String()
}

func TestProfileFlagErrorBecomesUsageError(t *testing.T) {
	isolateConfigEnv(t, "", "")

	err, sink := executeRootArgs(t, "profile", "create", "-x")
	if err == nil {
		t.Fatal("`profile create -x` returned nil, want the unknown-flag error")
	}
	var ue *usageError
	if !errors.As(err, &ue) {
		t.Fatalf("error %T = %v, want *usageError so main exits 2", err, err)
	}
	if !isUsageError(err) {
		t.Errorf("isUsageError(%v) = false, want true (that is main's exit-code branch)", err)
	}
	if !strings.Contains(err.Error(), "unknown shorthand flag") {
		t.Errorf("error = %v, want cobra's message preserved", err)
	}
	if !strings.Contains(sink, "unknown shorthand flag") {
		t.Errorf("captured output = %q, want the error printed for the user", sink)
	}
}

func TestProfileArgCountErrorBecomesUsageError(t *testing.T) {
	isolateConfigEnv(t, "", "")

	err, _ := executeRootArgs(t, "profile", "create")
	if err == nil {
		t.Fatal("`profile create` without a name returned nil, want the arg-count error")
	}
	if !isUsageError(err) {
		t.Fatalf("error %T = %v, want *usageError (exit 2)", err, err)
	}
	if !strings.Contains(err.Error(), "accepts 1 arg(s)") {
		t.Errorf("error = %v, want cobra's arg-count message preserved", err)
	}
}

func TestProfileListMarksActive(t *testing.T) {
	home := isolateConfigEnv(t, "", "work")
	seedDefault(t)

	var out bytes.Buffer
	if err := runProfileCreate(&out, "work", ""); err != nil {
		t.Fatalf("runProfileCreate(work) unexpected error: %v", err)
	}

	out.Reset()
	if err := runProfileList(&out); err != nil {
		t.Fatalf("runProfileList unexpected error: %v", err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("runProfileList printed %d lines, want 2:\n%s", len(lines), out.String())
	}
	if !strings.HasPrefix(lines[0], "  default") {
		t.Errorf("first line = %q, want an unmarked default row", lines[0])
	}
	if !strings.HasPrefix(lines[1], "* work") {
		t.Errorf("second line = %q, want work marked active", lines[1])
	}
	if !strings.Contains(lines[2-1], profilePath(t, home, "work")) {
		t.Errorf("active row = %q, want it to show the file path", lines[1])
	}
}

func TestProfileListFreshHomeShowsDefaultNotCreated(t *testing.T) {
	home := isolateConfigEnv(t, "", "")

	var out bytes.Buffer
	if err := runProfileList(&out); err != nil {
		t.Fatalf("runProfileList on a fresh home unexpected error: %v", err)
	}

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("runProfileList printed %d lines, want exactly the built-in default row:\n%s",
			len(lines), out.String())
	}
	if !strings.HasPrefix(lines[0], "* default") {
		t.Errorf("default row = %q, want it marked active (default is the default profile)", lines[0])
	}
	if !strings.Contains(lines[0], "not created yet") {
		t.Errorf("default row = %q, want a not-created note", lines[0])
	}
	if !strings.Contains(lines[0], profilePath(t, home, config.DefaultProfileName)) {
		t.Errorf("default row = %q, want the config.toml path", lines[0])
	}

	if _, err := os.Stat(filepath.Join(home, ".yagent")); !os.IsNotExist(err) {
		t.Errorf("profile list created %s (stat err = %v), want it read-only",
			filepath.Join(home, ".yagent"), err)
	}
}

func TestProfileListDefaultRowHasNoNoteWhenFileExists(t *testing.T) {
	isolateConfigEnv(t, "", "")
	seedDefault(t)

	var out bytes.Buffer
	if err := runProfileList(&out); err != nil {
		t.Fatalf("runProfileList unexpected error: %v", err)
	}
	if strings.Contains(out.String(), "not created yet") {
		t.Errorf("stdout = %q, want no not-created note when config.toml exists", out.String())
	}
	if !strings.HasPrefix(out.String(), "* default") {
		t.Errorf("stdout = %q, want default first and marked active", out.String())
	}
}

func TestProfileDeleteRefusesDefault(t *testing.T) {
	isolateConfigEnv(t, "", "")
	defaultPath := seedDefault(t)

	err := runProfileDelete(&bytes.Buffer{}, config.DefaultProfileName)
	if err == nil {
		t.Fatal("runProfileDelete(default) = nil, want refusal")
	}
	var ue *usageError
	if !errors.As(err, &ue) {
		t.Errorf("error %T = %v, want *usageError (exit 2)", err, err)
	}
	if _, statErr := os.Stat(defaultPath); statErr != nil {
		t.Errorf("default config was deleted despite the refusal: %v", statErr)
	}
}

func TestProfileDeleteRemovesFile(t *testing.T) {
	home := isolateConfigEnv(t, "", "")
	seedDefault(t)

	var out bytes.Buffer
	if err := runProfileCreate(&out, "work", ""); err != nil {
		t.Fatalf("runProfileCreate(work) unexpected error: %v", err)
	}

	out.Reset()
	if err := runProfileDelete(&out, "work"); err != nil {
		t.Fatalf("runProfileDelete(work) unexpected error: %v", err)
	}
	if _, err := os.Stat(profilePath(t, home, "work")); !os.IsNotExist(err) {
		t.Errorf("profile file still exists after delete: %v", err)
	}
	if !strings.Contains(out.String(), `deleted profile "work"`) {
		t.Errorf("stdout = %q, want a deleted-profile line", out.String())
	}

	err := runProfileDelete(&bytes.Buffer{}, "work")
	if err == nil {
		t.Fatal("second delete = nil, want an error")
	}
	var ue *usageError
	if errors.As(err, &ue) {
		t.Errorf("second delete error = %v, want a plain error (exit 1), not a usage error", err)
	}
}

func TestProfileDeleteWarnsWhenActive(t *testing.T) {
	home := isolateConfigEnv(t, "", "work")
	seedDefault(t)

	if err := runProfileCreate(&bytes.Buffer{}, "work", ""); err != nil {
		t.Fatalf("runProfileCreate(work) unexpected error: %v", err)
	}

	var out bytes.Buffer
	var deleteErr error
	stderr := captureStderr(t, func() {
		deleteErr = runProfileDelete(&out, "work")
	})
	if deleteErr != nil {
		t.Fatalf("runProfileDelete(active) unexpected error: %v", deleteErr)
	}
	if !strings.Contains(stderr, "is the active profile") {
		t.Errorf("stderr = %q, want a warning that the active profile is being deleted", stderr)
	}
	if _, err := os.Stat(profilePath(t, home, "work")); !os.IsNotExist(err) {
		t.Errorf("active profile was not deleted after the warning: %v", err)
	}
}

func TestProfilePathPrintsAbsolute(t *testing.T) {
	home := isolateConfigEnv(t, "", "work")

	var out bytes.Buffer
	if err := runProfilePath(&out, "work"); err != nil {
		t.Fatalf("runProfilePath(work) unexpected error: %v", err)
	}
	got := strings.TrimSpace(out.String())
	if want := profilePath(t, home, "work"); got != want {
		t.Errorf("runProfilePath(work) = %q, want %q", got, want)
	}
	if !filepath.IsAbs(got) {
		t.Errorf("runProfilePath(work) = %q, want an absolute path", got)
	}

	out.Reset()
	if err := runProfilePath(&out, ""); err != nil {
		t.Fatalf("runProfilePath(active) unexpected error: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != profilePath(t, home, "work") {
		t.Errorf("runProfilePath(active) = %q, want the work profile path", got)
	}

	out.Reset()
	if err := runProfilePath(&out, "ghost"); err != nil {
		t.Fatalf("runProfilePath(ghost) unexpected error: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != profilePath(t, home, "ghost") {
		t.Errorf("runProfilePath(ghost) = %q, want the computed path", got)
	}
}

func TestProfilePathHonorsConfigFlag(t *testing.T) {
	explicit := filepath.Join(t.TempDir(), "team.toml")
	isolateConfigEnv(t, explicit, "work")

	var out bytes.Buffer
	var err error
	stderr := captureStderr(t, func() {
		err = runProfilePath(&out, "")
	})
	if err != nil {
		t.Fatalf("runProfilePath with --config unexpected error: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != explicit {
		t.Errorf("runProfilePath = %q, want --config path %q", got, explicit)
	}
	if !strings.Contains(stderr, "ignored because --config") {
		t.Errorf("stderr = %q, want the --profile-ignored warning", stderr)
	}
}

func profileActivePath(home string) string {
	return filepath.Join(home, ".yagent", "active_profile")
}

func profileListMarker(t *testing.T, out, name string) string {
	t.Helper()
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line[1:])
		if len(fields) == 0 || fields[0] != name {
			continue
		}
		return line[:1]
	}
	t.Fatalf("`profile list` 输出里没有 %q 这一行：\n%s", name, out)
	return ""
}

func TestProfileUsePersistsSelection(t *testing.T) {
	home := isolateConfigEnv(t, "", "")
	seedDefault(t)
	if err := runProfileCreate(&bytes.Buffer{}, "work", ""); err != nil {
		t.Fatalf("runProfileCreate(work) unexpected error: %v", err)
	}

	var out bytes.Buffer
	if err := runProfileUse(&out, "work"); err != nil {
		t.Fatalf("runProfileUse(work) unexpected error: %v", err)
	}

	data, err := os.ReadFile(profileActivePath(home))
	if err != nil {
		t.Fatalf("read active_profile: %v", err)
	}
	if string(data) != "work\n" {
		t.Errorf("active_profile = %q, want %q", data, "work\n")
	}
	if !strings.Contains(out.String(), `active profile set to "work"`) {
		t.Errorf("stdout = %q, want it to name the selected profile", out.String())
	}
	if !strings.Contains(out.String(), "next launch") {
		t.Errorf("stdout = %q, want it to say the change applies on the next launch", out.String())
	}
}

func TestProfileUseRejectsMissingProfile(t *testing.T) {
	home := isolateConfigEnv(t, "", "")

	var out bytes.Buffer
	err := runProfileUse(&out, "nosuch")
	if err == nil {
		t.Fatal("runProfileUse(nosuch) = nil, want an error")
	}
	if isUsageError(err) {
		t.Errorf("error %v is a usage error, want a plain failure (exit 1): 缺文件不是命令行写错", err)
	}
	if !strings.Contains(err.Error(), "profile create") {
		t.Errorf("error = %q, want it to point at `yagent profile create`", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing on failure", out.String())
	}
	if _, statErr := os.Stat(profileActivePath(home)); !os.IsNotExist(statErr) {
		t.Errorf("failed use still wrote the preference (stat err = %v)", statErr)
	}
}

func TestProfileUseDefaultClearsPreferenceIdempotent(t *testing.T) {
	home := isolateConfigEnv(t, "", "")
	if err := config.WriteActiveProfile(config.HomeDir(), "work"); err != nil {
		t.Fatalf("seed preference: %v", err)
	}

	var out bytes.Buffer
	if err := runProfileUse(&out, config.DefaultProfileName); err != nil {
		t.Fatalf("runProfileUse(default) unexpected error: %v", err)
	}
	if _, err := os.Stat(profileActivePath(home)); !os.IsNotExist(err) {
		t.Fatalf("active_profile still exists after use default (stat err = %v)", err)
	}
	if !strings.Contains(out.String(), `active profile cleared (back to "default")`) {
		t.Errorf("stdout = %q, want it to say the preference was cleared", out.String())
	}
	if !strings.Contains(out.String(), "next launch") {
		t.Errorf("stdout = %q, want it to say the change applies on the next launch", out.String())
	}

	out.Reset()
	if err := runProfileUse(&out, config.DefaultProfileName); err != nil {
		t.Errorf("second runProfileUse(default) unexpected error: %v", err)
	}
}

func TestProfileUseRejectsInvalidName(t *testing.T) {
	home := isolateConfigEnv(t, "", "")

	for _, name := range []string{"../evil", "", "a/b", "..", "config"} {
		err := runProfileUse(&bytes.Buffer{}, name)
		if err == nil {
			t.Fatalf("runProfileUse(%q) = nil, want a usage error", name)
		}
		var ue *usageError
		if !errors.As(err, &ue) {
			t.Errorf("runProfileUse(%q) error %T = %v, want *usageError (exit 2)", name, err, err)
		}
	}

	if _, statErr := os.Stat(profileActivePath(home)); !os.IsNotExist(statErr) {
		t.Errorf("a rejected name still wrote the preference (stat err = %v)", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(home, "evil")); !os.IsNotExist(statErr) {
		t.Errorf("traversal name created %s (stat err = %v)", filepath.Join(home, "evil"), statErr)
	}
}

func TestProfileListMarkerFollowsActiveProfile(t *testing.T) {
	isolateConfigEnv(t, "", "")
	seedDefault(t)
	for _, name := range []string{"work", "other"} {
		if err := runProfileCreate(&bytes.Buffer{}, name, ""); err != nil {
			t.Fatalf("runProfileCreate(%s) unexpected error: %v", name, err)
		}
	}
	if err := config.WriteActiveProfile(config.HomeDir(), "work"); err != nil {
		t.Fatalf("seed preference: %v", err)
	}

	var out bytes.Buffer
	if err := runProfileList(&out); err != nil {
		t.Fatalf("runProfileList unexpected error: %v", err)
	}
	if got := profileListMarker(t, out.String(), "work"); got != "*" {
		t.Errorf("work 行标记 = %q, want * (偏好文件)\n%s", got, out.String())
	}
	if got := profileListMarker(t, out.String(), "default"); got != " " {
		t.Errorf("default 行标记 = %q, want unmarked\n%s", got, out.String())
	}

	t.Setenv(profileEnvVar, "other")
	out.Reset()
	if err := runProfileList(&out); err != nil {
		t.Fatalf("runProfileList with env unexpected error: %v", err)
	}
	if got := profileListMarker(t, out.String(), "other"); got != "*" {
		t.Errorf("other 行标记 = %q, want * (env wins over the preference)\n%s", got, out.String())
	}
	if got := profileListMarker(t, out.String(), "work"); got != " " {
		t.Errorf("work 行标记 = %q after the env override, want unmarked\n%s", got, out.String())
	}
}
