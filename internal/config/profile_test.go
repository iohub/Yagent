package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateProfileName(t *testing.T) {
	valid := []string{
		"a",
		"A",
		"0",
		"work",
		"team-1",
		"x_y",
		"MixedCase_99",
		strings.Repeat("a", 64),
	}
	for _, name := range valid {
		if err := ValidateProfileName(name); err != nil {
			t.Errorf("ValidateProfileName(%q) = %v, want nil", name, err)
		}
	}

	invalid := []string{
		"",

		" ",

		".", //
		"..",

		"../etc",

		"a/b",

		"a\\b",

		"/abs", //
		".hidden",

		"-x",

		"_x",

		"a.b",

		"a b",

		"工作",

		"a<b", //
		strings.Repeat("a", 65),
	}
	for _, name := range invalid {
		if err := ValidateProfileName(name); err == nil {
			t.Errorf("ValidateProfileName(%q) = nil, want error", name)
		}
	}
}

func TestNormalizeProfileName(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", DefaultProfileName},
		{"   ", DefaultProfileName},
		{"work", "work"},
		{"  work  ", "work"},

		{"default", DefaultProfileName},
	}
	for _, c := range cases {
		if got := NormalizeProfileName(c.in); got != c.want {
			t.Errorf("NormalizeProfileName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestProfileConfigPath(t *testing.T) {
	dir := t.TempDir()

	cases := []struct{ name, want string }{
		{"default", filepath.Join(dir, "config.toml")},
		{"", filepath.Join(dir, "config.toml")},

		{"work", filepath.Join(dir, "work.toml")},
		{"Team_1", filepath.Join(dir, "Team_1.toml")},
	}
	for _, c := range cases {
		got, err := ProfileConfigPath(dir, c.name)
		if err != nil {
			t.Fatalf("ProfileConfigPath(%q, %q) unexpected error: %v", dir, c.name, err)
		}
		if got != c.want {
			t.Errorf("ProfileConfigPath(%q, %q) = %q, want %q", dir, c.name, got, c.want)
		}
		if !filepath.IsAbs(got) {
			t.Errorf("ProfileConfigPath(%q, %q) = %q, want absolute path", dir, c.name, got)
		}
		if filepath.Dir(got) != filepath.Clean(dir) {
			t.Errorf("ProfileConfigPath(%q, %q) = %q escapes the config dir", dir, c.name, got)
		}
	}

	for _, name := range []string{"config", "..", "a/b", "a\\b", ".hidden", "-x"} {
		if _, err := ProfileConfigPath(dir, name); err == nil {
			t.Errorf("ProfileConfigPath(%q, %q) = nil error, want rejection", dir, name)
		}
	}

	blank, err := ProfileConfigPath(dir, "   ")
	if err != nil {
		t.Fatalf("ProfileConfigPath(blank) unexpected error: %v", err)
	}
	if want := filepath.Join(dir, "config.toml"); blank != want {
		t.Errorf("ProfileConfigPath(blank) = %q, want %q", blank, want)
	}

	if _, err := ProfileConfigPath("", "work"); err == nil {
		t.Error("ProfileConfigPath(\"\", \"work\") = nil error, want rejection")
	}

	got, err := ProfileConfigPath("config", "work")
	if err != nil {
		t.Fatalf("ProfileConfigPath(\"config\", \"work\") unexpected error: %v", err)
	}
	if want := filepath.Join("config", "work.toml"); got != want {
		t.Errorf("ProfileConfigPath(\"config\", \"work\") = %q, want %q", got, want)
	}
}

func TestProfileNameFromPath(t *testing.T) {
	cases := []struct{ path, want string }{
		{"/home/u/.yagent/config/config.toml", DefaultProfileName},
		{"config/config.toml", DefaultProfileName},
		{"config.toml", DefaultProfileName},
		{"/home/u/.yagent/config/work.toml", "work"},
		{"work.toml", "work"},
		{"/tmp/custom.conf", "custom"},

		{"/tmp/noext", "noext"},
	}
	for _, c := range cases {
		if got := ProfileNameFromPath(c.path); got != c.want {
			t.Errorf("ProfileNameFromPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}

	dir := t.TempDir()
	for _, name := range []string{DefaultProfileName, "work", "Team_1"} {
		path, err := ProfileConfigPath(dir, name)
		if err != nil {
			t.Fatalf("ProfileConfigPath(%q) unexpected error: %v", name, err)
		}
		if got := ProfileNameFromPath(path); got != name {
			t.Errorf("round trip %q -> %q -> %q, want back to %q", name, path, got, name)
		}
	}
}

func TestProfileNamesInDir(t *testing.T) {
	dir := t.TempDir()

	names, err := ProfileNamesInDir(dir)
	if err != nil {
		t.Fatalf("ProfileNamesInDir(empty dir) unexpected error: %v", err)
	}
	if len(names) != 0 {
		t.Errorf("ProfileNamesInDir(empty dir) = %v, want empty", names)
	}

	names, err = ProfileNamesInDir(filepath.Join(dir, "missing"))
	if err != nil {
		t.Fatalf("ProfileNamesInDir(missing dir) unexpected error: %v", err)
	}
	if len(names) != 0 {
		t.Errorf("ProfileNamesInDir(missing dir) = %v, want empty", names)
	}

	files := []string{
		"config.toml", // default
		"work.toml",   //
		"Team.toml",

		"alpha.toml", //
		"work.toml.1.tmp",

		"notes.md",

		"bad name.toml",
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatalf("write fixture %s: %v", f, err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.toml"), 0o755); err != nil {
		t.Fatalf("mkdir fixture: %v", err)
	}

	names, err = ProfileNamesInDir(dir)
	if err != nil {
		t.Fatalf("ProfileNamesInDir unexpected error: %v", err)
	}
	want := []string{DefaultProfileName, "Team", "alpha", "work"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("ProfileNamesInDir = %v, want %v", names, want)
	}
}
