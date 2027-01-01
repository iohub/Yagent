package embedbin

import (
	"os"
	"testing"
)

func TestFilePerm(t *testing.T) {
	cases := []struct {
		name string
		want os.FileMode
	}{
		{"plasma.pyz", 0o700},

		{"helper.py", 0o700},

		{"rg", 0o755},

		{"browser-control", 0o755},
		{"PLASMA.PYZ", 0o700},
	}
	for _, c := range cases {
		if got := filePerm(c.name); got != c.want {
			t.Errorf("filePerm(%q) = %04o，期望 %04o", c.name, got, c.want)
		}
	}
}
