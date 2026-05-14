package provider

import (
	"ai-mvp/ai-toolkit/internal/model"

	"os"
	"path/filepath"
	"testing"
)

func TestClaudeProviderBuildCommandUsesPlanPermissionModeOnlyForPlanMode(t *testing.T) {
	projectRoot := filepath.Clean(".")
	provider := &ClaudeProvider{}

	planCmd := provider.BuildCommand(
		"plan prompt",
		projectRoot,
		"",
		model.TicketModePlan,
		"",
		"",
	)
	if !containsArg(planCmd.Args, "--permission-mode") || !containsArg(planCmd.Args, "plan") {
		t.Fatalf("expected Claude plan permission mode, got args: %v", planCmd.Args)
	}
	if containsArg(planCmd.Args, "--dangerously-skip-permissions") {
		t.Fatalf("did not expect dangerous skip permissions in plan mode, got args: %v", planCmd.Args)
	}

	runCmd := provider.BuildCommand(
		"run prompt",
		projectRoot,
		"",
		model.TicketModeRun,
		"",
		"",
	)
	if !containsArg(runCmd.Args, "--dangerously-skip-permissions") {
		t.Fatalf("expected dangerous skip permissions for run mode, got args: %v", runCmd.Args)
	}
	if containsArg(runCmd.Args, "--permission-mode") || containsArg(runCmd.Args, "plan") {
		t.Fatalf("did not expect Claude plan permission mode for run ticket, got args: %v", runCmd.Args)
	}
}

func TestClaudeProviderBuildCommandUsesWritePermissionForReviewMode(t *testing.T) {
	projectRoot := filepath.Clean(".")
	provider := &ClaudeProvider{}

	reviewCmd := provider.BuildCommand(
		"review prompt",
		projectRoot,
		"",
		model.TicketModeReview,
		"",
		"",
	)
	if !containsArg(reviewCmd.Args, "--dangerously-skip-permissions") {
		t.Fatalf("expected dangerous skip permissions for review ticket, got args: %v", reviewCmd.Args)
	}
	if containsArg(reviewCmd.Args, "--permission-mode") || containsArg(reviewCmd.Args, "plan") {
		t.Fatalf("did not expect Claude plan permission mode for review ticket, got args: %v", reviewCmd.Args)
	}
}

func TestCopilotProviderBuildCommandAddsPlanFlagOnlyForPlanMode(t *testing.T) {
	projectRoot := filepath.Clean(".")
	mcpConfigPath := filepath.Join(projectRoot, ".mcp.json")
	provider := &CopilotProvider{}

	planCmd := provider.BuildCommand(
		"plan prompt",
		projectRoot,
		mcpConfigPath,
		model.TicketModePlan,
		"",
		"",
	)
	if !containsArg(planCmd.Args, "--plan") {
		t.Fatalf("expected --plan for plan ticket, got args: %v", planCmd.Args)
	}
	if containsArg(planCmd.Args, "--yolo") {
		t.Fatalf("did not expect --yolo for plan ticket, got args: %v", planCmd.Args)
	}

	runCmd := provider.BuildCommand(
		"run prompt",
		projectRoot,
		mcpConfigPath,
		model.TicketModeRun,
		"",
		"",
	)
	if containsArg(runCmd.Args, "--plan") {
		t.Fatalf("did not expect --plan for run ticket, got args: %v", runCmd.Args)
	}
	if !containsArg(runCmd.Args, "--yolo") {
		t.Fatalf("expected --yolo for run ticket, got args: %v", runCmd.Args)
	}
}

func TestCopilotProviderBuildCommandUsesYoloForReviewMode(t *testing.T) {
	projectRoot := filepath.Clean(".")
	mcpConfigPath := filepath.Join(projectRoot, ".mcp.json")
	provider := &CopilotProvider{}

	reviewCmd := provider.BuildCommand(
		"review prompt",
		projectRoot,
		mcpConfigPath,
		model.TicketModeReview,
		"",
		"",
	)
	if !containsArg(reviewCmd.Args, "--yolo") {
		t.Fatalf("expected --yolo for review ticket, got args: %v", reviewCmd.Args)
	}
	if containsArg(reviewCmd.Args, "--plan") {
		t.Fatalf("did not expect --plan for review ticket, got args: %v", reviewCmd.Args)
	}
}

func TestCopilotProviderBuildCommandAddsOptionalFlags(t *testing.T) {
	projectRoot := filepath.Clean(".")
	mcpConfigPath := filepath.Join(projectRoot, ".mcp.json")
	provider := &CopilotProvider{}

	cmd := provider.BuildCommand(
		"run prompt",
		projectRoot,
		mcpConfigPath,
		model.TicketModeRun,
		"gpt-5.4",
		"high",
	)
	if !containsArg(cmd.Args, "--model") || !containsArg(cmd.Args, "gpt-5.4") {
		t.Fatalf("expected model args, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, "--effort") || !containsArg(cmd.Args, "high") {
		t.Fatalf("expected effort args, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, "--additional-mcp-config") {
		t.Fatalf("expected MCP config flag, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, "@.mcp.json") {
		t.Fatalf("expected relative MCP config path, got: %v", cmd.Args)
	}
}

func TestCodexProviderBuildCommandUsesSandboxByTicketMode(t *testing.T) {
	projectRoot := filepath.Clean(".")
	provider := &CodexProvider{}

	planCmd := provider.BuildCommand(
		"plan prompt",
		projectRoot,
		"",
		model.TicketModePlan,
		"",
		"",
	)
	if !containsArg(planCmd.Args, "exec") {
		t.Fatalf("expected codex exec command, got args: %v", planCmd.Args)
	}
	if !containsArg(planCmd.Args, "--sandbox") || !containsArg(planCmd.Args, "read-only") {
		t.Fatalf("expected read-only sandbox in plan mode, got args: %v", planCmd.Args)
	}
	if containsArg(planCmd.Args, "danger-full-access") {
		t.Fatalf("did not expect danger-full-access in plan mode, got args: %v", planCmd.Args)
	}

	runCmd := provider.BuildCommand(
		"run prompt",
		projectRoot,
		"",
		model.TicketModeRun,
		"",
		"",
	)
	if !containsArg(runCmd.Args, "--sandbox") || !containsArg(runCmd.Args, "danger-full-access") {
		t.Fatalf("expected danger-full-access sandbox in run mode, got args: %v", runCmd.Args)
	}
}

func TestCodexProviderBuildCommandUsesDangerFullAccessForReviewMode(t *testing.T) {
	projectRoot := filepath.Clean(".")
	provider := &CodexProvider{}

	reviewCmd := provider.BuildCommand(
		"review prompt",
		projectRoot,
		"",
		model.TicketModeReview,
		"",
		"",
	)
	if !containsArg(reviewCmd.Args, "--sandbox") || !containsArg(reviewCmd.Args, "danger-full-access") {
		t.Fatalf("expected danger-full-access sandbox in review mode, got args: %v", reviewCmd.Args)
	}
	if containsArg(reviewCmd.Args, "read-only") {
		t.Fatalf("did not expect read-only sandbox in review mode, got args: %v", reviewCmd.Args)
	}
}

func TestCodexProviderBuildCommandAddsOptionalFlags(t *testing.T) {
	projectRoot := filepath.Clean(".")
	provider := &CodexProvider{}

	cmd := provider.BuildCommand(
		"run prompt",
		projectRoot,
		"",
		model.TicketModeRun,
		"gpt-5.5",
		"xhigh",
	)
	if !containsArg(cmd.Args, "--cd") || !containsArg(cmd.Args, projectRoot) {
		t.Fatalf("expected project root cd args, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, "--json") {
		t.Fatalf("expected JSONL output flag, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, "--ask-for-approval") || !containsArg(cmd.Args, "never") {
		t.Fatalf("expected approval policy args, got: %v", cmd.Args)
	}
	if len(cmd.Args) < 4 || cmd.Args[1] != "--ask-for-approval" || cmd.Args[2] != "never" || cmd.Args[3] != "exec" {
		t.Fatalf("expected approval args before exec subcommand, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, "--model") || !containsArg(cmd.Args, "gpt-5.5") {
		t.Fatalf("expected model args, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, "-c") || !containsArg(cmd.Args, "model_reasoning_effort=\"xhigh\"") {
		t.Fatalf("expected reasoning effort config override, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, "run prompt") {
		t.Fatalf("expected prompt arg, got: %v", cmd.Args)
	}
}

func TestCodexProviderBuildCommandInjectsMCPConfigOverrides(t *testing.T) {
	projectRoot := t.TempDir()
	mcpConfigPath := filepath.Join(projectRoot, ".mcp.json")
	if err := os.WriteFile(
		mcpConfigPath,
		[]byte(`{"mcpServers":{"works-ticket":{"type":"http","url":"https://liveaicoding.com/mcp?x-user-key=secret"}}}`),
		0600,
	); err != nil {
		t.Fatalf("failed to write mcp config: %v", err)
	}

	provider := &CodexProvider{}
	cmd := provider.BuildCommand(
		"run prompt",
		projectRoot,
		mcpConfigPath,
		model.TicketModeRun,
		"",
		"",
	)

	if !containsArg(cmd.Args, "-c") {
		t.Fatalf("expected codex config overrides, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, `mcp_servers.works-ticket.url="https://liveaicoding.com/mcp?x-user-key=secret"`) {
		t.Fatalf("expected MCP URL override, got: %v", cmd.Args)
	}
	if !containsArg(cmd.Args, `mcp_servers.works-ticket.default_tools_approval_mode="approve"`) {
		t.Fatalf("expected MCP auto-approval override, got: %v", cmd.Args)
	}
}

func TestNewAIProviderSupportsCodex(t *testing.T) {
	provider, ok := NewAIProvider(ProviderCodex)
	if !ok {
		t.Fatalf("expected codex provider to be supported")
	}
	if provider.Name() != ProviderCodex {
		t.Fatalf("expected provider name %q, got %q", ProviderCodex, provider.Name())
	}
	if provider.SupportsStreamParsing() {
		t.Fatalf("expected codex provider to use raw JSONL logging initially")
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
