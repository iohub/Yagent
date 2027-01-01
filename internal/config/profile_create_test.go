package config

//

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func profileCreatePath(t *testing.T, dir, name string) string {
	t.Helper()
	path, err := ProfileConfigPath(dir, name)
	if err != nil {
		t.Fatalf("ProfileConfigPath(%q, %q) unexpected error: %v", dir, name, err)
	}
	return path
}

func seedProfileFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := profileCreatePath(t, dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func templateBytes(t *testing.T) []byte {
	t.Helper()
	ref := filepath.Join(t.TempDir(), "ref.toml")
	if _, err := EnsureConfigExists(ref); err != nil {
		t.Fatalf("EnsureConfigExists(ref) unexpected error: %v", err)
	}
	data, err := os.ReadFile(ref)
	if err != nil {
		t.Fatalf("read template reference: %v", err)
	}
	return data
}

func TestCreateProfileCopiesDefault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "config")
	content := "# default\nuse_provider = \"p\"\n"
	defaultPath := seedProfileFile(t, dir, DefaultProfileName, content)

	path, source, err := CreateProfile(dir, "work", "")
	if err != nil {
		t.Fatalf("CreateProfile(work) unexpected error: %v", err)
	}
	if want := profileCreatePath(t, dir, "work"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	if source != DefaultProfileName {
		t.Errorf("source = %q, want %q", source, DefaultProfileName)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read created profile: %v", err)
	}
	if !bytes.Equal(got, []byte(content)) {
		t.Errorf("created profile = %q, want the bytes of default %q", got, content)
	}

	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat created profile: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("created profile mode = %o, want 600", perm)
	}

	if data, err := os.ReadFile(defaultPath); err != nil || string(data) != content {
		t.Errorf("default profile changed: %q (err = %v)", data, err)
	}
}

func TestCreateProfileWithoutFromFallsBackToTemplate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")

	path, source, err := CreateProfile(dir, "work", "")
	if err != nil {
		t.Fatalf("CreateProfile(work) unexpected error: %v", err)
	}
	if source != "" {
		t.Errorf("source = %q, want the empty string (built-in template)", source)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read created profile: %v", err)
	}
	if !bytes.Equal(got, templateBytes(t)) {
		t.Errorf("created profile (%d bytes) does not match the embedded template", len(got))
	}

	if _, err := os.Stat(profileCreatePath(t, dir, DefaultProfileName)); !os.IsNotExist(err) {
		t.Errorf("creating a named profile also created config.toml (stat err = %v), want it untouched", err)
	}
}

func TestCreateProfileFromDefaultWhenDefaultMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")

	path, source, err := CreateProfile(dir, "copy1", DefaultProfileName)
	if err != nil {
		t.Fatalf("CreateProfile(copy1, from=default) unexpected error: %v", err)
	}
	if source != "" {
		t.Errorf("source = %q, want the empty string (template fallback)", source)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read created profile: %v", err)
	}
	if !bytes.Equal(got, templateBytes(t)) {
		t.Errorf("created profile (%d bytes) does not match the embedded template", len(got))
	}
	if _, err := os.Stat(profileCreatePath(t, dir, DefaultProfileName)); !os.IsNotExist(err) {
		t.Errorf("--from default created config.toml (stat err = %v), want it untouched", err)
	}
}

func TestCreateProfileCopiesNamedSource(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")
	seedProfileFile(t, dir, DefaultProfileName, "# default\n")
	seedProfileFile(t, dir, "infra", "# from infra\n")

	path, source, err := CreateProfile(dir, "work", "infra")
	if err != nil {
		t.Fatalf("CreateProfile(work, from=infra) unexpected error: %v", err)
	}
	if source != "infra" {
		t.Errorf("source = %q, want infra", source)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read created profile: %v", err)
	}
	if string(got) != "# from infra\n" {
		t.Errorf("created profile = %q, want the bytes of infra", got)
	}
}

func TestCreateProfileRejectsExistingTarget(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")
	workPath := seedProfileFile(t, dir, "work", "# keep me\n")

	_, _, err := CreateProfile(dir, "work", "")
	if err == nil {
		t.Fatal("CreateProfile(work) = nil, want an error: work already exists")
	}
	if !errors.Is(err, ErrProfileExists) {
		t.Errorf("error = %v, want errors.Is(ErrProfileExists)", err)
	}
	var usage *ProfileUsageError
	if errors.As(err, &usage) {
		t.Errorf("error = %v classified as a usage error, want a plain failure (已存在不是命令行写错)", err)
	}

	data, readErr := os.ReadFile(workPath)
	if readErr != nil {
		t.Fatalf("read existing profile: %v", readErr)
	}
	if string(data) != "# keep me\n" {
		t.Errorf("existing profile was rewritten: %q, want it untouched", data)
	}
}

func TestCreateProfileRejectsMissingNamedSource(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")

	_, _, err := CreateProfile(dir, "copy2", "ghost")
	if err == nil {
		t.Fatal("CreateProfile(copy2, from=ghost) = nil, want an error")
	}
	if !errors.Is(err, ErrProfileSourceMissing) {
		t.Errorf("error = %v, want errors.Is(ErrProfileSourceMissing)", err)
	}
	var usage *ProfileUsageError
	if errors.As(err, &usage) {
		t.Errorf("error = %v classified as a usage error, want a plain failure (缺文件不是命令行写错)", err)
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			t.Fatalf("read config dir: %v", readErr)
		}
		if len(entries) != 0 {
			t.Errorf("a failed create left %d entries in %s, want none", len(entries), dir)
		}
	}
}

func TestCreateProfileRejectsInvalidNames(t *testing.T) {
	for _, name := range []string{"", " ", "../evil", "a/b", ".hidden", "config"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "config")

			_, _, err := CreateProfile(dir, name, "")
			if err == nil {
				t.Fatalf("CreateProfile(%q) = nil, want an error", name)
			}
			var usage *ProfileUsageError
			if !errors.As(err, &usage) {
				t.Errorf("CreateProfile(%q) error = %v, want *ProfileUsageError (改命令行就能修好)", name, err)
			}
			if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
				entries, readErr := os.ReadDir(dir)
				if readErr != nil {
					t.Fatalf("read config dir: %v", readErr)
				}
				if len(entries) != 0 {
					t.Errorf("rejected name %q created %d entries, want none", name, len(entries))
				}
			}
		})
	}
}

func TestCreateProfileRejectsSelfCopy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "config")

	_, _, err := CreateProfile(dir, "work", "work")
	if err == nil {
		t.Fatal("CreateProfile(work, from=work) = nil, want a self-copy error")
	}
	var usage *ProfileUsageError
	if !errors.As(err, &usage) {
		t.Errorf("error = %v, want *ProfileUsageError", err)
	}
	if !strings.Contains(err.Error(), "being created") {
		t.Errorf("error = %v, want it to say the source is the target", err)
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			t.Fatalf("read config dir: %v", readErr)
		}
		if len(entries) != 0 {
			t.Errorf("a rejected self-copy created %d entries, want none", len(entries))
		}
	}

	seedProfileFile(t, dir, "taken", "# taken\n")
	if _, _, err := CreateProfile(dir, "taken", "taken"); !errors.Is(err, ErrProfileExists) {
		t.Errorf("CreateProfile(taken, from=taken) error = %v, want ErrProfileExists (已存在优先于自拷)", err)
	}

	freshDir := filepath.Join(t.TempDir(), "fresh")
	if _, _, err := CreateProfile(freshDir, DefaultProfileName, DefaultProfileName); err == nil {
		t.Fatal("CreateProfile(default, from=default) = nil, want a self-copy error on a fresh dir")
	}

	path, source, err := CreateProfile(freshDir, DefaultProfileName, "")
	if err != nil {
		t.Fatalf("CreateProfile(default) unexpected error: %v", err)
	}
	if source != "" {
		t.Errorf("source = %q, want the empty string (template)", source)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("CreateProfile(default) did not create %s: %v", path, err)
	}
}
