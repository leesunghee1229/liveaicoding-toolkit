package runner

import (
	"strings"
	"testing"

	"ai-mvp/ai-toolkit/internal/config"
	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/provider"
)

func TestBuildPlanPromptUsesDefaultAndTicketKey(t *testing.T) {
	pm := NewProcessManager(".", 1, &config.AppConfig{}, &provider.ClaudeProvider{})

	prompt := pm.buildPrompt(model.RunningTicket{
		TicketKey: "WORKS_AUTH_1",
		Mode:      model.TicketModePlan,
	})

	if !strings.Contains(prompt, "WORKS_AUTH_1 티켓의 작업 계획을 작성하세요") {
		t.Fatalf("expected ticket key instruction in prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "절대 파일을 수정하지 말것") {
		t.Fatalf("expected default plan prompt in prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "append_ticket") {
		t.Fatalf("expected append_ticket instruction in prompt, got: %s", prompt)
	}
}

func TestBuildPlanPromptUsesConfiguredPlanPrompt(t *testing.T) {
	pm := NewProcessManager(".", 1, &config.AppConfig{
		PlanPrompt: "{ticketKey} 전용 계획만 작성",
	}, &provider.ClaudeProvider{})

	prompt := pm.buildPrompt(model.RunningTicket{
		TicketKey: "WORKS_AUTH_2",
		Mode:      model.TicketModePlan,
	})

	if !strings.Contains(prompt, "WORKS_AUTH_2 전용 계획만 작성") {
		t.Fatalf("expected configured plan prompt replacement, got: %s", prompt)
	}
}

func TestBuildReviewPromptRequiresSingleFinalCommentAfterSubagentCompletion(t *testing.T) {
	pm := NewProcessManager(".", 1, &config.AppConfig{}, &provider.ClaudeProvider{})

	prompt := pm.buildPrompt(model.RunningTicket{
		TicketKey: "WORKS_AUTH_REVIEW_1",
		Mode:      model.TicketModeReview,
	})

	if !strings.Contains(prompt, "background subagent나 read_agent를 사용했다면") {
		t.Fatalf("expected background subagent instruction in review prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "MCP add_comment는") || !strings.Contains(prompt, "정확히 1회") {
		t.Fatalf("expected single final add_comment instruction in review prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "review 실행 1회당 댓글은 1개만 허용") {
		t.Fatalf("expected duplicate comment prohibition in review prompt, got: %s", prompt)
	}
}
