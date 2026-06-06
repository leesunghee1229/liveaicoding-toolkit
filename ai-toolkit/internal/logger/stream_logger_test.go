package logger

import (
	"os"
	"strings"
	"testing"

	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/provider"
)

func TestStreamLoggerParsesCodexExecJSONAndDetectsMissingPlanComment(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "codex-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_92", logFile, provider.ProviderCodex, false)
	stream := strings.Join([]string{
		`{"type":"thread.started","thread_id":"019dd3a8-dd1c-7a72-99ed-b3fd0ff2b543"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"티켓 본문과 기존 댓글부터 확인한 뒤 계획을 정리하겠습니다."}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"works-ticket","tool":"get_ticket_detail","status":"failed","error":{"message":"user cancelled MCP tool call"}}}`,
		`{"type":"item.completed","item":{"id":"item_2","type":"web_search","query":"time: {\"utc_offset\":\"+09:00\"}","action":{"type":"search"}}}`,
		`{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"티켓 상세 조회가 계속 막혀 있어 계획을 작성하지 않았습니다."}}`,
		`{"type":"turn.completed","usage":{"input_tokens":126539,"cached_input_tokens":115584,"output_tokens":1472,"reasoning_output_tokens":914}}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if logger.stats.ThreadID == "" {
		t.Fatal("expected codex thread id to be captured")
	}
	if logger.stats.ToolUseCount != 2 {
		t.Fatalf("expected 2 tool uses from codex items, got %d", logger.stats.ToolUseCount)
	}
	if logger.stats.TextBlocks != 2 {
		t.Fatalf("expected 2 agent messages, got %d", logger.stats.TextBlocks)
	}
	if logger.stats.NumTurns != 1 {
		t.Fatalf("expected 1 completed turn, got %d", logger.stats.NumTurns)
	}
	if logger.stats.InputTokens != 126539 {
		t.Fatalf("expected input tokens to be parsed, got %d", logger.stats.InputTokens)
	}
	if logger.stats.CachedInputTokens != 115584 {
		t.Fatalf("expected cached input tokens to be parsed, got %d", logger.stats.CachedInputTokens)
	}
	if logger.stats.OutputTokens != 1472 {
		t.Fatalf("expected output tokens to be parsed, got %d", logger.stats.OutputTokens)
	}
	if logger.stats.ReasoningOutputTokens != 914 {
		t.Fatalf("expected reasoning tokens to be parsed, got %d", logger.stats.ReasoningOutputTokens)
	}

	validationErr := logger.ValidateCompletion(model.TicketModePlan)
	if validationErr == nil {
		t.Fatal("expected missing append_ticket validation error")
	}
	if !strings.Contains(validationErr.Error(), "append_ticket") {
		t.Fatalf("expected validation error to mention append_ticket, got: %v", validationErr)
	}
}

func TestStreamLoggerAcceptsCodexPlanWhenAppendTicketSucceeds(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "codex-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_92", logFile, provider.ProviderCodex, false)
	stream := strings.Join([]string{
		`{"type":"thread.started","thread_id":"thread-success"}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"works-ticket","tool":"append_ticket","status":"completed"}}`,
		`{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"계획을 본문에 추가했습니다."}}`,
		`{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":20}}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModePlan); err != nil {
		t.Fatalf("expected successful append_ticket validation, got: %v", err)
	}
}

func TestStreamLoggerAcceptsCodexReviewWhenAddCommentSucceeds(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "codex-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_92", logFile, provider.ProviderCodex, false)
	stream := strings.Join([]string{
		`{"type":"thread.started","thread_id":"thread-review-success"}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"works-ticket","tool":"add_comment","status":"completed"}}`,
		`{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"코드 리뷰 댓글을 등록했습니다."}}`,
		`{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":20}}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModeReview); err != nil {
		t.Fatalf("expected successful add_comment validation for review mode, got: %v", err)
	}
}

func TestStreamLoggerAcceptsCodexAssistantMessageToolCall(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "codex-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_92", logFile, provider.ProviderCodex, false)
	stream := strings.Join([]string{
		`{"type":"assistant.message_delta","message":{"content":[{"type":"tool_use","id":"call_append_ticket","name":"mcp__works_ticket__append_ticket","input":{"ticketKey":"LIVEAI_PREOPEN1_92"}}]}}`,
		`{"type":"assistant.message","message":{"content":[{"type":"tool_use","id":"call_append_ticket","name":"mcp__works_ticket__append_ticket","input":{"ticketKey":"LIVEAI_PREOPEN1_92","body":"계획"}}]}}`,
		`{"type":"assistant.turn_end","usage":{"input_tokens":10,"output_tokens":5}}`,
		`{"type":"result","subtype":"success"}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModePlan); err != nil {
		t.Fatalf("expected assistant.message append_ticket to validate, got: %v", err)
	}
	if logger.stats.NumTurns != 1 {
		t.Fatalf("expected assistant.turn_end to count one turn, got %d", logger.stats.NumTurns)
	}
}

func TestStreamLoggerDoesNotLetCodexDeltaProgressHideFinalToolSuccess(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "codex-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_92", logFile, provider.ProviderCodex, false)
	stream := strings.Join([]string{
		`{"type":"assistant.message_delta","message":{"content":[{"type":"tool_use","id":"call_append_ticket","name":"mcp__works_ticket__append_ticket","status":"in_progress","input":{"ticketKey":"LIVEAI_PREOPEN1_92"}}]}}`,
		`{"type":"assistant.message","message":{"content":[{"type":"tool_use","id":"call_append_ticket","name":"mcp__works_ticket__append_ticket","status":"completed","input":{"ticketKey":"LIVEAI_PREOPEN1_92","body":"계획"}}]}}`,
		`{"type":"assistant.turn_end"}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModePlan); err != nil {
		t.Fatalf("expected final append_ticket success not to be hidden by delta, got: %v", err)
	}
	if logger.stats.ToolUseCount != 1 {
		t.Fatalf("expected only final tool call to be counted, got %d", logger.stats.ToolUseCount)
	}
}

func TestStreamLoggerDoesNotAcceptCodexTextMentionAsToolCall(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "codex-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_92", logFile, provider.ProviderCodex, false)
	stream := strings.Join([]string{
		`{"type":"assistant.message","message":{"content":[{"type":"text","text":"append_ticket 도구를 호출했다고 가정하고 계획을 설명합니다."}]}}`,
		`{"type":"assistant.turn_end"}`,
		`{"type":"result","subtype":"success"}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	validationErr := logger.ValidateCompletion(model.TicketModePlan)
	if validationErr == nil {
		t.Fatal("expected text-only append_ticket mention to fail validation")
	}
	if logger.stats.ToolUseCount != 0 {
		t.Fatalf("expected no tool calls from text-only message, got %d", logger.stats.ToolUseCount)
	}
}

func TestStreamLoggerAcceptsCodexRunCompleteTicketFromFunctionCall(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "codex-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_92", logFile, provider.ProviderCodex, false)
	stream := strings.Join([]string{
		`{"type":"assistant.message","message":{"content":[{"type":"function_call","call_id":"call_complete","function":{"name":"complete_ticket","arguments":"{\"ticketKey\":\"LIVEAI_PREOPEN1_92\"}"},"status":"completed"}]}}`,
		`{"type":"assistant.turn_end"}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModeRun); err != nil {
		t.Fatalf("expected complete_ticket function call to validate, got: %v", err)
	}
}

func TestStreamLoggerAcceptsCopilotPlanWhenAppendTicketSucceeds(t *testing.T) {
	// Copilot CLI는 tool.execution_start / tool.execution_complete 이벤트 포맷을 사용한다.
	// append_ticket MCP 도구 호출 성공 시 ValidateCompletion(plan)이 통과하는지 검증한다.
	logFile, err := os.CreateTemp(t.TempDir(), "copilot-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_108", logFile, provider.ProviderCopilot, false)
	stream := strings.Join([]string{
		// 도구 시작: toolCallId → toolName 매핑 저장
		`{"type":"tool.execution_start","data":{"toolCallId":"call_1","toolName":"append_ticket","mcpServerName":"works-ticket","mcpToolName":"append_ticket","turnId":"1"}}`,
		// 도구 완료: success=true → recordToolSuccess 호출
		`{"type":"tool.execution_complete","data":{"toolCallId":"call_1","success":true,"result":{"content":"OK"},"turnId":"1"}}`,
		// 어시스턴트 최종 메시지
		`{"type":"assistant.message","data":{"content":"계획을 본문에 추가했습니다.","turnId":"1"}}`,
		// 최종 결과
		`{"type":"result","exitCode":0,"usage":{"premiumRequests":1,"totalApiDurationMs":1000}}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModePlan); err != nil {
		t.Fatalf("copilot: expected successful append_ticket validation, got: %v", err)
	}
}

func TestStreamLoggerAcceptsCopilotReviewWhenAddCommentSucceeds(t *testing.T) {
	// Copilot CLI가 review 모드에서 add_comment를 호출하면 검증 통과하는지 확인한다.
	// assistant.reasoning 이벤트(노이즈)는 무시되어야 한다.
	logFile, err := os.CreateTemp(t.TempDir(), "copilot-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_108", logFile, provider.ProviderCopilot, false)
	stream := strings.Join([]string{
		// 노이즈 이벤트 — 무시되어야 함
		`{"type":"assistant.reasoning"}`,
		// 도구 시작
		`{"type":"tool.execution_start","data":{"toolCallId":"call_rev_1","toolName":"add_comment","mcpServerName":"works-ticket","mcpToolName":"add_comment","turnId":"1"}}`,
		// 도구 완료
		`{"type":"tool.execution_complete","data":{"toolCallId":"call_rev_1","success":true,"result":{"content":"OK"},"turnId":"1"}}`,
		`{"type":"result","exitCode":0}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModeReview); err != nil {
		t.Fatalf("copilot review: expected successful add_comment validation, got: %v", err)
	}
}

func TestStreamLoggerCopilotFailsValidationWhenAddCommentMissing(t *testing.T) {
	// Copilot CLI가 add_comment 없이 assistant.turn_end/result 이벤트만 출력했을 때
	// 검증이 올바르게 실패하는지 확인한다. (실제 오류 재현 시나리오)
	logFile, err := os.CreateTemp(t.TempDir(), "copilot-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_108", logFile, provider.ProviderCopilot, false)
	stream := strings.Join([]string{
		`{"type":"assistant.reasoning"}`,
		`{"type":"assistant.turn_end"}`,
		`{"type":"result"}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	validationErr := logger.ValidateCompletion(model.TicketModeReview)
	if validationErr == nil {
		t.Fatal("copilot: expected validation error when add_comment is missing")
	}
	if !strings.Contains(validationErr.Error(), "add_comment") {
		t.Fatalf("copilot: expected error to mention add_comment, got: %v", validationErr)
	}
}

func TestStreamLoggerCopilotAssistantMessageFormatDetectsAddComment(t *testing.T) {
	// Copilot CLI의 실제 이벤트 흐름(tool.execution_start/complete)으로
	// add_comment MCP 도구 호출이 정확히 감지되는지 검증한다.
	// mcp__works_ticket__add_comment 접두사 포맷도 normalizeToolName으로 처리되어야 한다.
	logFile, err := os.CreateTemp(t.TempDir(), "copilot-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_108", logFile, provider.ProviderCopilot, false)
	stream := strings.Join([]string{
		// toolName에 접두사가 붙은 경우 — normalizeToolName이 add_comment로 변환해야 함
		`{"type":"tool.execution_start","data":{"toolCallId":"call_ac","toolName":"mcp__works_ticket__add_comment","mcpServerName":"works-ticket","mcpToolName":"add_comment","turnId":"1"}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call_ac","success":true,"result":{"content":"댓글 등록 완료"},"turnId":"1"}}`,
		`{"type":"result","exitCode":0}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModeReview); err != nil {
		t.Fatalf("copilot assistant.message add_comment: expected validation pass, got: %v", err)
	}
}

func TestStreamLoggerAcceptsCopilotWorksTicketHyphenAddComment(t *testing.T) {
	// 운영 로그에서는 MCP 도구명이 works-ticket-add_comment 형태로 기록될 수 있다.
	// review 후처리 검증이 이 하이픈 prefix 형식을 add_comment 성공으로 집계하는지 확인한다.
	logFile, err := os.CreateTemp(t.TempDir(), "copilot-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_108", logFile, provider.ProviderCopilot, false)
	stream := strings.Join([]string{
		`{"type":"tool.execution_start","data":{"toolCallId":"call_hyphen_add_comment","toolName":"works-ticket-add_comment","arguments":{"ticketKey":"LIVEAI_PREOPEN1_108","body":"리뷰 결과"},"turnId":"9","mcpServerName":"works-ticket","mcpToolName":"add_comment"}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call_hyphen_add_comment","success":true,"result":{"content":"댓글이 추가되었습니다."},"turnId":"9"}}`,
		`{"type":"assistant.message","data":{"content":"리뷰 댓글을 등록했습니다.","turnId":"9"}}`,
		`{"type":"result","exitCode":0}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModeReview); err != nil {
		t.Fatalf("copilot works-ticket-add_comment: expected validation pass, got: %v", err)
	}
}

func TestStreamLoggerAcceptsCopilotWorksTicketHyphenCompleteTicket(t *testing.T) {
	// run 모드도 Copilot MCP 도구명이 works-ticket-complete_ticket로 기록될 수 있으므로
	// 동일한 하이픈 prefix 형식이 complete_ticket 성공으로 집계되는지 확인한다.
	logFile, err := os.CreateTemp(t.TempDir(), "copilot-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_108", logFile, provider.ProviderCopilot, false)
	stream := strings.Join([]string{
		`{"type":"tool.execution_start","data":{"toolCallId":"call_hyphen_complete_ticket","toolName":"works-ticket-complete_ticket","arguments":{"ticketKey":"LIVEAI_PREOPEN1_108","body":"완료 보고"},"turnId":"9","mcpServerName":"works-ticket","mcpToolName":"complete_ticket"}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call_hyphen_complete_ticket","success":true,"result":{"content":"티켓이 완료되었습니다."},"turnId":"9"}}`,
		`{"type":"result","exitCode":0}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	if err := logger.ValidateCompletion(model.TicketModeRun); err != nil {
		t.Fatalf("copilot works-ticket-complete_ticket: expected validation pass, got: %v", err)
	}
}

func TestStreamLoggerFailsWhenRequiredCommentToolSucceedsTwice(t *testing.T) {
	// 같은 review 실행 안에서 add_comment가 두 번 성공하면
	// 중간 댓글 + 최종 댓글이 함께 남을 수 있으므로 후처리 검증이 실패해야 한다.
	logFile, err := os.CreateTemp(t.TempDir(), "copilot-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_108", logFile, provider.ProviderCopilot, false)
	stream := strings.Join([]string{
		`{"type":"tool.execution_start","data":{"toolCallId":"call_first_comment","toolName":"works-ticket-add_comment","arguments":{"ticketKey":"LIVEAI_PREOPEN1_108","body":"1차 리뷰"},"turnId":"15","mcpServerName":"works-ticket","mcpToolName":"add_comment"}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call_first_comment","success":true,"result":{"content":"댓글이 추가되었습니다."},"turnId":"15"}}`,
		`{"type":"tool.execution_start","data":{"toolCallId":"call_second_comment","toolName":"works-ticket-add_comment","arguments":{"ticketKey":"LIVEAI_PREOPEN1_108","body":"최종 리뷰"},"turnId":"16","mcpServerName":"works-ticket","mcpToolName":"add_comment"}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call_second_comment","success":true,"result":{"content":"댓글이 추가되었습니다."},"turnId":"16"}}`,
		`{"type":"result","exitCode":0}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	validationErr := logger.ValidateCompletion(model.TicketModeReview)
	if validationErr == nil {
		t.Fatal("expected validation error when add_comment succeeds twice")
	}
	if !strings.Contains(validationErr.Error(), "2회 성공") {
		t.Fatalf("expected duplicate add_comment error, got: %v", validationErr)
	}
}

func TestStreamLoggerReportsCodexAssistantMessageToolFailure(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "codex-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_92", logFile, provider.ProviderCodex, false)
	stream := strings.Join([]string{
		`{"type":"assistant.message","message":{"content":[{"type":"mcp_tool_call","id":"call_detail","server":"works-ticket","tool":"get_ticket_detail","status":"failed","error":{"message":"403 forbidden"}}]}}`,
		`{"type":"assistant.turn_end"}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	validationErr := logger.ValidateCompletion(model.TicketModePlan)
	if validationErr == nil {
		t.Fatal("expected missing append_ticket validation error")
	}
	if !strings.Contains(validationErr.Error(), "get_ticket_detail=403 forbidden") {
		t.Fatalf("expected failure summary to include get_ticket_detail reason, got: %v", validationErr)
	}
}

func TestStreamLoggerCopilotReasoningWithTextDoesNotBreakToolDetection(t *testing.T) {
	// assistant.reasoning 이벤트(text 포함/미포함 모두)는 도구 집계에 영향을 주면 안 된다.
	// 이후에 등장하는 add_comment 도구 호출을 여전히 정확히 감지하는지 검증한다.
	logFile, err := os.CreateTemp(t.TempDir(), "copilot-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	logger := NewStreamLogger("LIVEAI_PREOPEN1_108", logFile, provider.ProviderCopilot, false)
	stream := strings.Join([]string{
		// 추론 이벤트 — text 필드 포함 (o-series 추론 모델에서 출력될 수 있음)
		`{"type":"assistant.reasoning","text":"티켓 상세를 먼저 조회하고 댓글을 작성해야 한다."}`,
		// 추론 이벤트 — text 필드 없음 (구형 포맷)
		`{"type":"assistant.reasoning"}`,
		// 실제 도구 호출 (Copilot 실제 이벤트 포맷)
		`{"type":"tool.execution_start","data":{"toolCallId":"call_rea_1","toolName":"add_comment","mcpServerName":"works-ticket","mcpToolName":"add_comment","turnId":"1"}}`,
		`{"type":"tool.execution_complete","data":{"toolCallId":"call_rea_1","success":true,"result":{"content":"OK"},"turnId":"1"}}`,
		`{"type":"result","exitCode":0,"usage":{"premiumRequests":1,"totalApiDurationMs":5000}}`,
	}, "\n")

	logger.ProcessStream(strings.NewReader(stream))

	// 추론 이벤트는 도구 집계에 영향을 주면 안 됨 — add_comment 1건만 계산
	if logger.stats.ToolUseCount != 1 {
		t.Fatalf("expected 1 tool use (add_comment only), got %d", logger.stats.ToolUseCount)
	}

	// 검증은 통과해야 함
	if err := logger.ValidateCompletion(model.TicketModeReview); err != nil {
		t.Fatalf("copilot with reasoning events: expected validation pass, got: %v", err)
	}
}

// TestStreamLoggerLastTextContentSavedFromClaudeAssistant 는 Claude 스트림에서
// 마지막으로 수신된 텍스트 블록이 LastTextContent()로 조회 가능한지 확인한다.
// run 모드에서 AI가 complete_ticket 대신 텍스트로 마무리했을 때 복구에 사용되는 핵심 필드다.
func TestStreamLoggerLastTextContentSavedFromClaudeAssistant(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "claude-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	// Claude stream-json 포맷: assistant 이벤트 안에 text 블록이 포함된다
	sl := NewStreamLogger("DEVDOC_TEMP_37", logFile, "claude", true)
	stream := strings.Join([]string{
		// 첫 번째 텍스트 블록 — 마지막에 덮어써져야 함
		`{"type":"assistant","message":{"content":[{"type":"text","text":"먼저 분석을 시작합니다."}]}}`,
		// 두 번째 텍스트 블록 — 이것이 마지막 텍스트가 되어야 함
		`{"type":"assistant","message":{"content":[{"type":"text","text":"최종 보고서: findings JSON ..."}]}}`,
		`{"type":"result","subtype":"success","cost_usd":0.01,"num_turns":2,"usage":{"input_tokens":100,"output_tokens":50}}`,
	}, "\n")

	sl.ProcessStream(strings.NewReader(stream))

	// 마지막 텍스트 블록이 저장되어야 함
	got := sl.LastTextContent()
	if got != "최종 보고서: findings JSON ..." {
		t.Fatalf("LastTextContent() = %q; want '최종 보고서: findings JSON ...'", got)
	}
}

// TestStreamLoggerLastTextContentEmptyWhenNoTextBlock 은 텍스트 블록이 없었을 때
// LastTextContent()가 빈 문자열을 반환하는지 확인한다.
func TestStreamLoggerLastTextContentEmptyWhenNoTextBlock(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "claude-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	// 텍스트 블록 없이 도구 호출만 포함
	sl := NewStreamLogger("TICKET_1", logFile, "claude", true)
	stream := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"call_1","name":"complete_ticket","input":{"ticketKey":"TICKET_1","body":"완료"}}]}}`,
		`{"type":"result","subtype":"success","cost_usd":0.01,"num_turns":1,"usage":{"input_tokens":50,"output_tokens":20}}`,
	}, "\n")

	sl.ProcessStream(strings.NewReader(stream))

	if got := sl.LastTextContent(); got != "" {
		t.Fatalf("LastTextContent() = %q; want empty string when no text block emitted", got)
	}
}

// TestStreamLoggerValidateCompletionIncludesClaudeErrorOnMaxIterations 는
// Claude result.subtype=error (예: max_iterations 초과) 시 ValidateCompletion 에러 메시지에
// Claude 원본 오류 내용이 포함되는지 확인한다.
// 이 정보 없이는 로그 요약만 보고 원인을 파악하기 매우 어렵다.
func TestStreamLoggerValidateCompletionIncludesClaudeErrorOnMaxIterations(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "claude-log-*.txt")
	if err != nil {
		t.Fatalf("failed to create temp log file: %v", err)
	}
	defer logFile.Close()

	sl := NewStreamLogger("DEVDOC_TEMP_37", logFile, "claude", true)
	// Claude max_turns 초과 시 result 이벤트: subtype=error, error="Maximum iterations reached"
	stream := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"최종 보고서를 작성합니다."}]}}`,
		`{"type":"result","subtype":"error","error":"Maximum iterations reached","cost_usd":0.5,"num_turns":27,"usage":{"input_tokens":109165,"output_tokens":24705}}`,
	}, "\n")

	sl.ProcessStream(strings.NewReader(stream))

	// run 모드에서 complete_ticket 미호출이므로 검증 실패해야 함
	validationErr := sl.ValidateCompletion(model.TicketModeRun)
	if validationErr == nil {
		t.Fatal("expected validation error for missing complete_ticket")
	}

	// Claude 원본 오류 메시지가 검증 에러에 포함되어야 한다
	if !strings.Contains(validationErr.Error(), "Maximum iterations reached") {
		t.Fatalf(
			"expected validation error to contain Claude error message, got: %v",
			validationErr,
		)
	}
}
