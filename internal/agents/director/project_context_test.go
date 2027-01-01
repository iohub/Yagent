//

package director

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestComputeProjectID(t *testing.T) {
	t.Run("empty path yields default", func(t *testing.T) {
		if got := ComputeProjectID(""); got != "default" {
			t.Errorf("ComputeProjectID(\"\") = %q, want \"default\"", got)
		}
	})

	t.Run("root and dot paths yield root prefix", func(t *testing.T) {
		for _, p := range []string{"/", "."} {
			got := ComputeProjectID(p)
			if !strings.HasPrefix(got, "root_") {
				t.Errorf("ComputeProjectID(%q) = %q, want prefix \"root_\"", p, got)
			}
		}
	})

	t.Run("sanitizes special characters to underscores", func(t *testing.T) {
		got := ComputeProjectID("/home/user/my project.v2")
		if !strings.HasPrefix(got, "my_project_v2_") {
			t.Errorf("ComputeProjectID = %q, want prefix \"my_project_v2_\"", got)
		}
	})

	t.Run("deterministic with sha256-based suffix", func(t *testing.T) {
		path := "/home/user/myproj"
		got1 := ComputeProjectID(path)
		got2 := ComputeProjectID(path)
		if got1 != got2 {
			t.Errorf("ComputeProjectID should be deterministic, got %q vs %q", got1, got2)
		}
		h := sha256.Sum256([]byte(path))
		wantHash := hex.EncodeToString(h[:])[:8]
		if want := "myproj_" + wantHash; got1 != want {
			t.Errorf("ComputeProjectID = %q, want %q", got1, want)
		}
	})

	t.Run("different paths yield different ids", func(t *testing.T) {
		if ComputeProjectID("/home/a") == ComputeProjectID("/home/b") {
			t.Error("different paths should yield different project IDs")
		}
	})

	t.Run("truncates long base to 100 chars", func(t *testing.T) {
		path := "/x/" + strings.Repeat("a", 150)
		got := ComputeProjectID(path)
		if len(got) != 109 {
			t.Errorf("len(ComputeProjectID) = %d, want 109", len(got))
		}
		if !strings.HasPrefix(got, strings.Repeat("a", 100)+"_") {
			t.Errorf("ComputeProjectID should start with 100 'a's followed by underscore, got %q", got)
		}
	})
}
