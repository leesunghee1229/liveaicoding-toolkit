package runner

import (
	"strings"
	"testing"
)

func TestRedactSensitiveCLIArgMasksMCPQuerySecret(t *testing.T) {
	arg := `mcp_servers.works-ticket.url="https://liveaicoding.com/mcp?x-user-hp=01000000000&x-user-key=secret-value"`

	got := redactSensitiveCLIArg(arg)

	if got == arg {
		t.Fatalf("expected secret to be redacted")
	}
	if strings.Contains(got, "secret-value") {
		t.Fatalf("redacted arg still contains secret: %s", got)
	}
	if !containsArg([]string{got}, `mcp_servers.works-ticket.url="https://liveaicoding.com/mcp?x-user-hp=01000000000&x-user-key=****"`) {
		t.Fatalf("unexpected redacted arg: %s", got)
	}
}

func containsArg(args []string, target string) bool {
	for _, arg := range args {
		if arg == target {
			return true
		}
	}
	return false
}
