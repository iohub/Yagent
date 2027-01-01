package director

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	os.Setenv("YAGENT_TELEMETRY", "off")
	os.Exit(m.Run())
}
