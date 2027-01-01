package projectid_test

import (
	"strings"
	"testing"

	"yagent/internal/agents/director"
	"yagent/internal/projectid"
)

func TestComputeGoldenTable(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"", "default"},
		{"/", "root_8a5edab2"},
		{".", "root_cdb4ee2a"},
		{"/home/user/myproj", "myproj_f1022b97"},
		{"/home/user/my project.v2", "my_project_v2_55d327da"},
		{"/Users/ydl/iohub/yagent", "yagent_77506fcd"},
		{"/home/a", "a_29ce3852"},
	}
	for _, c := range cases {
		if got := projectid.Compute(c.path); got != c.want {
			t.Errorf("Compute(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestComputeTruncatesBaseTo100(t *testing.T) {
	got := projectid.Compute("/x/" + strings.Repeat("a", 150))
	if len(got) != 109 {
		t.Errorf("len = %d, want 109 (100 base + \"_\" + 8 hex)", len(got))
	}
	if !strings.HasPrefix(got, strings.Repeat("a", 100)+"_") {
		t.Errorf("前缀不符: %q", got[:110])
	}
}

func TestDirectorForwardsToProjectid(t *testing.T) {
	for _, p := range []string{"", "/Users/ydl/iohub/yagent", "/home/user/my project.v2"} {
		if a, b := director.ComputeProjectID(p), projectid.Compute(p); a != b {
			t.Errorf("director=%q 与 projectid=%q 对 %q 不一致", a, b, p)
		}
	}
}
