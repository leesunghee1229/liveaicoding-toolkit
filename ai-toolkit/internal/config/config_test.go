package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveMCPURLPrefersToolkitConfig(t *testing.T) {
	mcpPath := filepath.Join(t.TempDir(), ".mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{
		"mcpServers": {
			"works-ticket": { "url": "https://from-mcp.example.com/mcp" }
		}
	}`), 0600); err != nil {
		t.Fatalf("write .mcp.json: %v", err)
	}

	got, err := ResolveMCPURL("https://from-toolkit.example.com/mcp", mcpPath)
	if err != nil {
		t.Fatalf("ResolveMCPURL returned error: %v", err)
	}
	if got != "https://from-toolkit.example.com/mcp" {
		t.Fatalf("MCP URL = %s, want toolkit mcpUrl", got)
	}
}

func TestResolveMCPURLReadsMCPServersWorksTicket(t *testing.T) {
	mcpPath := filepath.Join(t.TempDir(), ".mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{
		"mcpServers": {
			"works-ticket": { "url": "https://from-mcp-servers.example.com/mcp" }
		}
	}`), 0600); err != nil {
		t.Fatalf("write .mcp.json: %v", err)
	}

	got, err := ResolveMCPURL("", mcpPath)
	if err != nil {
		t.Fatalf("ResolveMCPURL returned error: %v", err)
	}
	if got != "https://from-mcp-servers.example.com/mcp" {
		t.Fatalf("MCP URL = %s, want mcpServers works-ticket URL", got)
	}
}

func TestResolveMCPURLReadsServersWorksTicket(t *testing.T) {
	mcpPath := filepath.Join(t.TempDir(), ".mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{
		"servers": {
			"works-ticket": { "url": "https://from-servers.example.com/mcp" }
		}
	}`), 0600); err != nil {
		t.Fatalf("write .mcp.json: %v", err)
	}

	got, err := ResolveMCPURL("", mcpPath)
	if err != nil {
		t.Fatalf("ResolveMCPURL returned error: %v", err)
	}
	if got != "https://from-servers.example.com/mcp" {
		t.Fatalf("MCP URL = %s, want servers works-ticket URL", got)
	}
}

func TestResolveMCPURLReturnsEmptyWhenNoConfigExists(t *testing.T) {
	got, err := ResolveMCPURL("", filepath.Join(t.TempDir(), ".mcp.json"))
	if err != nil {
		t.Fatalf("ResolveMCPURL returned error: %v", err)
	}
	if got != "" {
		t.Fatalf("MCP URL = %s, want empty", got)
	}
}

func TestShouldProcessTicketKeyFiltersByProjectKeyBoundary(t *testing.T) {
	// projectKey는 ticketKey의 단순 prefix가 아니라 "projectKey + _" 경계로만 매칭해야 한다.
	appConfig := &AppConfig{ProjectKey: "WORKS_AUTH"}

	if !appConfig.ShouldProcessTicketKey("WORKS_AUTH_1") {
		t.Fatal("expected WORKS_AUTH_1 to match projectKey WORKS_AUTH")
	}
	if appConfig.ShouldProcessTicketKey("WORKS_AUTHORITY_1") {
		t.Fatal("expected WORKS_AUTHORITY_1 to be rejected because underscore boundary is missing")
	}
	if appConfig.ShouldProcessTicketKey("WORKS_1") {
		t.Fatal("expected WORKS_1 to be rejected for projectKey WORKS_AUTH")
	}
}

func TestShouldProcessTicketKeyAllowsAllWhenProjectKeyUnset(t *testing.T) {
	// projectKey 미설정은 기존 동작과 동일하게 모든 프로젝트 티켓을 처리한다.
	appConfig := &AppConfig{}

	if !appConfig.ShouldProcessTicketKey("LIVEAI_PREOPEN1_144") {
		t.Fatal("expected ticket to be allowed when projectKey is unset")
	}
}

func TestShouldProcessTicketKeyTrimsProjectKey(t *testing.T) {
	// .ai-toolkit.json에서 공백이 섞여 들어와도 같은 프로젝트 티켓만 감지해야 한다.
	appConfig := &AppConfig{ProjectKey: "  LIVEAI_PREOPEN1  "}

	if !appConfig.ShouldProcessTicketKey("LIVEAI_PREOPEN1_144") {
		t.Fatal("expected trimmed projectKey to match ticket key")
	}
}
