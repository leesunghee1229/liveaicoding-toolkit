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

func TestBuildRunPromptRequiresSingleFinalCompleteTicket(t *testing.T) {
	pm := NewProcessManager(".", 1, &config.AppConfig{}, &provider.ClaudeProvider{})

	prompt := pm.buildPrompt(model.RunningTicket{
		TicketKey: "WORKS_AUTH_RUN_1",
		Mode:      model.TicketModeRun,
	})

	// RUN 모드는 일반 텍스트 응답이 아니라 MCP complete_ticket 호출로만 완료된다.
	// 기본 프롬프트에서 이 지시가 빠지면 AI가 최종 요약만 남기고 종료해 후처리 검증이 실패할 수 있다.
	if !strings.Contains(prompt, "MCP complete_ticket 도구를 정확히 1회 호출") {
		t.Fatalf("expected exact single complete_ticket instruction in run prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "마지막 단계에서만") {
		t.Fatalf("expected final-step complete_ticket instruction in run prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "일반 텍스트 응답이나 요약 작성은 티켓 완료로 인정되지 않습니다") {
		t.Fatalf("expected text-only completion prohibition in run prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "WORKS_AUTH_RUN_1 티켓은 complete_ticket 호출이 성공해야만 done 상태가 됩니다") {
		t.Fatalf("expected ticket-specific done instruction in run prompt, got: %s", prompt)
	}
}

func TestBuildRunPromptAppendsCompletionInstructionToConfiguredPrompt(t *testing.T) {
	pm := NewProcessManager(".", 1, &config.AppConfig{
		PromptTemplate: "{ticketKey} 커스텀 작업만 수행",
	}, &provider.ClaudeProvider{})

	prompt := pm.buildPrompt(model.RunningTicket{
		TicketKey: "WORKS_AUTH_RUN_2",
		Mode:      model.TicketModeRun,
	})

	// 사용자가 promptTemplate을 설정해도 RUN 완료 워크플로는 시스템 필수 지시로 보강되어야 한다.
	// 그렇지 않으면 커스텀 프롬프트가 기본 complete_ticket 지시를 덮어써 같은 장애가 재발한다.
	if !strings.Contains(prompt, "WORKS_AUTH_RUN_2 커스텀 작업만 수행") {
		t.Fatalf("expected configured prompt replacement, got: %s", prompt)
	}
	if !strings.Contains(prompt, "MCP complete_ticket 도구를 정확히 1회 호출") {
		t.Fatalf("expected appended complete_ticket instruction for configured prompt, got: %s", prompt)
	}
	if !strings.Contains(prompt, "complete_ticket 호출 전에 최종 응답만 작성하고 종료하지 마세요") {
		t.Fatalf("expected no-final-text-before-tool instruction, got: %s", prompt)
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
