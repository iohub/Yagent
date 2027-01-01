package agents

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv(fakeMCPEnv) != "" {
		runFakeAgentsMCPServer()
		os.Exit(0)
	}

	os.Setenv("YAGENT_TELEMETRY", "off")

	home, err := os.MkdirTemp("", "yagent-agents-test-home-")
	if err != nil {
		os.Exit(1)
	}
	os.Setenv("HOME", home)

	code := m.Run()

	os.RemoveAll(home)
	os.Exit(code)
}
