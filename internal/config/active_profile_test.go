package config

//
//

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func activeProfileTestHome(t *testing.T) (home, configHome string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	configHome = filepath.Join(home, ".yagent")
	if got := HomeDir(); got != configHome {
		t.Fatalf("HomeDir() = %q, want %q (t.Setenv(\"HOME\") 没有生效，后续断言全不可信)", got, configHome)
	}
	return home, configHome
}

func TestActiveProfileHomeDirFollowsHome(t *testing.T) {
	home, configHome := activeProfileTestHome(t)

	if got, want := HomeDir(), filepath.Join(home, ".yagent"); got != want {
		t.Errorf("HomeDir() = %q, want %q", got, want)
	}
	if got, want := ActiveProfilePath(""), filepath.Join(HomeDir(), "active_profile"); got != want {
		t.Errorf("ActiveProfilePath(\"\") = %q, want %q", got, want)
	}
	if got, want := ActiveProfilePath(""), filepath.Join(home, ".yagent", "active_profile"); got != want {
		t.Errorf("ActiveProfilePath(\"\") = %q, want %q", got, want)
	}
	if dir := filepath.Dir(ActiveProfilePath("")); dir != configHome {
		t.Errorf("active_profile 落点目录 = %q, want %q", dir, configHome)
	}
}

func TestActiveProfilePathUsesInjectedConfigHome(t *testing.T) {
	const injected = "/tmp/yagent-profile-injected"
	if got, want := ActiveProfilePath(injected), filepath.Join(injected, "active_profile"); got != want {
		t.Errorf("ActiveProfilePath(%q) = %q, want %q", injected, got, want)
	}
	activeProfileTestHome(t)
	if got, want := ActiveProfilePath("   "), filepath.Join(HomeDir(), "active_profile"); got != want {
		t.Errorf("ActiveProfilePath(\"   \") = %q, want %q", got, want)
	}
}

func TestReadActiveProfileFallbackStates(t *testing.T) {
	cases := []struct {
		name    string
		write   bool
		content string
		want    string
	}{
		{name: "missing file means no preference", write: false, want: ""},
		{name: "empty file means no preference", write: true, content: "", want: ""},
		{name: "whitespace only means no preference", write: true, content: "  \n\n ", want: ""},
		{name: "plain name", write: true, content: "work\n", want: "work"},
		{name: "surrounding spaces are trimmed", write: true, content: "  work  \n", want: "work"},
		{name: "no trailing newline still parses", write: true, content: "infra", want: "infra"},
		{name: "hyphen and underscore are legal", write: true, content: "team-2_x\n", want: "team-2_x"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, configHome := activeProfileTestHome(t)
			if c.write {
				if err := os.MkdirAll(configHome, 0o755); err != nil {
					t.Fatalf("mkdir configHome: %v", err)
				}
				if err := os.WriteFile(ActiveProfilePath(configHome), []byte(c.content), 0o600); err != nil {
					t.Fatalf("seed active_profile: %v", err)
				}
			}

			got, err := ReadActiveProfile(configHome)
			if err != nil {
				t.Fatalf("ReadActiveProfile() unexpected error: %v（缺失/空白都不是错误）", err)
			}
			if got != c.want {
				t.Errorf("ReadActiveProfile() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestReadActiveProfileRejectsUnusableNames(t *testing.T) {
	names := []string{
		"garbage/../x",
		"..",
		"a b",
		"-x",
		".hidden",
		"work.toml",

		strings.Repeat("a", 65),

		"a/b",
	}

	for _, name := range names {
		t.Run(strings.ReplaceAll(name, "/", "_"), func(t *testing.T) {
			_, configHome := activeProfileTestHome(t)
			if err := os.MkdirAll(configHome, 0o755); err != nil {
				t.Fatalf("mkdir configHome: %v", err)
			}
			if err := os.WriteFile(ActiveProfilePath(configHome), []byte(name+"\n"), 0o600); err != nil {
				t.Fatalf("seed active_profile: %v", err)
			}

			got, err := ReadActiveProfile(configHome)
			if err == nil {
				t.Fatalf("ReadActiveProfile() = (%q, nil), want an error for %q", got, name)
			}
			if got != "" {
				t.Errorf("ReadActiveProfile() = %q on error, want the empty string (no half-trusted name)", got)
			}
			if !strings.Contains(err.Error(), ActiveProfilePath(configHome)) {
				t.Errorf("error = %q, want it to name %q", err, ActiveProfilePath(configHome))
			}
		})
	}

	t.Run("config with trailing space is rejected only because of the space", func(t *testing.T) {
		if err := ValidateProfileName("config"); err != nil {
			t.Fatalf("ValidateProfileName(\"config\") = %v, want nil (文法层放行，路径层才拒绝)", err)
		}
		if err := ValidateProfileName("config "); err == nil {
			t.Error("ValidateProfileName(\"config \") = nil, want rejection (尾随空格不在文法内)")
		}
	})
}

func TestWriteActiveProfileRoundTrip(t *testing.T) {
	_, configHome := activeProfileTestHome(t)

	path := ActiveProfilePath(configHome)
	if err := WriteActiveProfile(configHome, "work"); err != nil {
		t.Fatalf("WriteActiveProfile(work) unexpected error: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read active_profile: %v", err)
	}
	if string(data) != "work\n" {
		t.Errorf("active_profile content = %q, want %q", data, "work\n")
	}

	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat active_profile: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("active_profile mode = %o, want 600", perm)
	}

	got, err := ReadActiveProfile(configHome)
	if err != nil {
		t.Fatalf("ReadActiveProfile() after write unexpected error: %v", err)
	}
	if got != "work" {
		t.Errorf("round trip = %q, want work", got)
	}

	if err := WriteActiveProfile(configHome, "  infra  "); err != nil {
		t.Fatalf("WriteActiveProfile(\"  infra  \") unexpected error: %v", err)
	}
	got, err = ReadActiveProfile(configHome)
	if err != nil {
		t.Fatalf("ReadActiveProfile() after spaced write unexpected error: %v", err)
	}
	if got != "infra" {
		t.Errorf("trimmed round trip = %q, want infra", got)
	}
}

func TestWriteActiveProfileDefaultDeletesFile(t *testing.T) {
	_, configHome := activeProfileTestHome(t)
	path := ActiveProfilePath(configHome)

	if err := WriteActiveProfile(configHome, "work"); err != nil {
		t.Fatalf("seed preference: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("seed preference file missing: %v", err)
	}

	if err := WriteActiveProfile(configHome, " default "); err != nil {
		t.Fatalf("WriteActiveProfile(default) unexpected error: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("active_profile still exists after selecting default (stat err = %v)", err)
	}

	got, err := ReadActiveProfile(configHome)
	if err != nil {
		t.Fatalf("ReadActiveProfile() after default unexpected error: %v", err)
	}
	if got != "" {
		t.Errorf("ReadActiveProfile() = %q after default, want the empty string", got)
	}

	if err := WriteActiveProfile(configHome, DefaultProfileName); err != nil {
		t.Errorf("WriteActiveProfile(default) on a missing file unexpected error: %v", err)
	}
}

func TestWriteActiveProfileRejectsInvalidNameWithoutSideEffects(t *testing.T) {
	names := []string{
		"infra/../evil",
		"../evil",
		"",
		"a b",
		".hidden",
		"config.toml",
		strings.Repeat("a", 65),
	}

	for _, name := range names {
		t.Run(strings.ReplaceAll(name, "/", "_"), func(t *testing.T) {
			_, configHome := activeProfileTestHome(t)
			if err := os.MkdirAll(configHome, 0o755); err != nil {
				t.Fatalf("mkdir configHome: %v", err)
			}

			if err := WriteActiveProfile(configHome, name); err == nil {
				t.Fatalf("WriteActiveProfile(%q) = nil, want an error", name)
			}

			entries, err := os.ReadDir(configHome)
			if err != nil {
				t.Fatalf("read configHome: %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("rejected write left %d entries in %s, want none", len(entries), configHome)
			}
			if _, statErr := os.Stat(filepath.Join(filepath.Dir(configHome), "evil")); !os.IsNotExist(statErr) {
				t.Errorf("traversal name created %s (stat err = %v)", filepath.Join(filepath.Dir(configHome), "evil"), statErr)
			}
		})
	}
}

func TestWriteActiveProfileCreatesMissingDir(t *testing.T) {
	_, configHome := activeProfileTestHome(t)

	fresh := filepath.Join(configHome, "nested", "deeper")
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Fatalf("fixture broken: %s already exists (stat err = %v)", fresh, err)
	}

	if err := WriteActiveProfile(fresh, "work"); err != nil {
		t.Fatalf("WriteActiveProfile on a missing dir unexpected error: %v", err)
	}
	if st, err := os.Stat(fresh); err != nil || !st.IsDir() {
		t.Fatalf("dir %s was not created (stat err = %v)", fresh, err)
	}

	got, err := ReadActiveProfile(fresh)
	if err != nil {
		t.Fatalf("ReadActiveProfile() unexpected error: %v", err)
	}
	if got != "work" {
		t.Errorf("round trip = %q, want work", got)
	}
}

func TestClearActiveProfileIsIdempotent(t *testing.T) {
	_, configHome := activeProfileTestHome(t)
	path := ActiveProfilePath(configHome)

	if err := ClearActiveProfile(configHome); err != nil {
		t.Fatalf("ClearActiveProfile on missing file unexpected error: %v", err)
	}

	if err := WriteActiveProfile(configHome, "work"); err != nil {
		t.Fatalf("seed preference: %v", err)
	}
	if err := ClearActiveProfile(configHome); err != nil {
		t.Fatalf("ClearActiveProfile unexpected error: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("active_profile still exists after clear (stat err = %v)", err)
	}

	if err := ClearActiveProfile(configHome); err != nil {
		t.Errorf("second ClearActiveProfile unexpected error: %v", err)
	}
}
