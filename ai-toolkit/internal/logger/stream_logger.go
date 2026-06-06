package logger

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"ai-mvp/ai-toolkit/internal/logging"
	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/provider"
)

// ─────────────────────────────────────────────────────
// logger.go — AI CLI 스트림 출력 실시간 파싱 및 로깅
//
// Claude --output-format stream-json 은 줄 단위(NDJSON)로 이벤트를 출력한다.
// Copilot --output-format json 도 JSONL 형식으로 출력한다.
// Codex exec --json 도 JSONL 형식으로 출력한다.
//
// StreamLogger는 이 스트림을 읽어서:
//   1. 원본 줄을 로그 파일에 그대로 기록 (디버깅용 raw 로그)
//   2. JSON을 파싱하여 주요 이벤트를 콘솔에 실시간 출력 (운영 모니터링)
//   3. 프로세스 완료 시 요약 통계 출력 (토큰, 비용, 도구 호출 수 등)
//
// Claude: 구조화된 이벤트 파싱 (system, assistant, result)
// Copilot: raw JSONL 로깅 + 기본 이벤트 감지
// Codex: exec --json 이벤트 스키마를 해석해 도구/메시지/토큰 사용량을 집계
// ─────────────────────────────────────────────────────

// toolFailure 는 도구 실행 실패 한 건의 핵심 정보를 보관한다.
// 후속 검증에서 "필수 도구가 호출됐는지" 뿐 아니라 "실패했는지"까지 판별할 때 사용한다.
type toolFailure struct {
	toolName string
	message  string
}

// ProcessStats 는 AI CLI 프로세스 실행 중 수집되는 통계 정보다.
type ProcessStats struct {
	NumTurns              int     // 대화 턴 수
	InputTokens           int     // 입력 토큰 수
	CachedInputTokens     int     // 캐시 적중 입력 토큰 수
	OutputTokens          int     // 출력 토큰 수
	ReasoningOutputTokens int     // 추론 토큰 수 (Codex turn.completed 등에서 제공)
	CostUSD               float64 // API 호출 비용 (USD)
	DurationMs            int64   // claude 보고 실행 시간 (밀리초)
	ToolUseCount          int     // 도구 호출 횟수
	TextBlocks            int     // 텍스트 응답 블록 수
	Result                string  // 최종 결과 ("success" 또는 "error")
	ErrorMessage          string  // 에러 발생 시 메시지
	SessionID             string  // claude 세션 ID
	ThreadID              string  // codex thread.started 에서 받은 thread ID

	// Copilot 전용 통계 — result 이벤트의 usage 필드에서 수집
	PremiumRequests   int // Copilot 프리미엄 요청 수
	CodeLinesAdded    int // 코드 추가 라인 수
	CodeLinesRemoved  int // 코드 삭제 라인 수
	CodeFilesModified int // 수정된 파일 수
}

// StreamLogger 는 AI CLI(Claude/Copilot/Codex)의 스트림 출력을 실시간으로 파싱하고 로깅한다.
// 프로세스별로 하나의 StreamLogger 인스턴스가 생성된다.
type StreamLogger struct {
	ticketKey             string       // 티켓 키 (로그 접두사 및 요약 로그에 사용)
	logFile               *os.File     // raw 출력을 기록할 로그 파일
	startTime             time.Time    // 프로세스 시작 시각 (경과 시간 계산용)
	stats                 ProcessStats // 실행 통계 (프로세스 완료 시 요약에 사용)
	providerName          string       // AI 프로바이더 이름 ("claude" 또는 "copilot")
	supportsStreamParsing bool         // 구조화된 스트림 파싱 지원 여부
	attemptedTools        map[string]int
	successfulTools       map[string]int
	failedTools           []toolFailure
	seenToolEventIDs      map[string]struct{}
	// Copilot 전용: tool.execution_start에서 toolCallId→toolName 매핑을 저장하고
	// tool.execution_complete에서 toolCallId로 toolName을 조회할 때 사용한다.
	pendingCopilotTools map[string]string
	// AI가 complete_ticket 대신 텍스트 응답으로 마무리할 때 복구에 사용할 마지막 텍스트 내용.
	// handleTextBlock에서 갱신되며 LastTextContent()로 읽는다.
	lastTextContent string
}

// NewStreamLogger 는 새로운 StreamLogger를 생성한다.
// ticketKey: 티켓 키 (로그 접두사 및 요약 로그에 표시)
// logFile: raw 출력을 기록할 파일 핸들 (호출자가 Close 책임)
// providerName: AI 프로바이더 이름 (로그 헤더에 표시)
// supportsStreamParsing: 구조화된 이벤트 파싱 지원 여부
func NewStreamLogger(ticketKey string, logFile *os.File, providerName string, supportsStreamParsing bool) *StreamLogger {
	return &StreamLogger{
		ticketKey:             ticketKey,
		logFile:               logFile,
		startTime:             time.Now(),
		providerName:          providerName,
		supportsStreamParsing: supportsStreamParsing,
		attemptedTools:        make(map[string]int),
		successfulTools:       make(map[string]int),
		seenToolEventIDs:      make(map[string]struct{}),
		pendingCopilotTools:   make(map[string]string),
	}
}

// WriteLogHeader 는 로그 파일 최상단에 프로세스 실행 정보 헤더를 기록한다.
func (sl *StreamLogger) WriteLogHeader(prompt string) {
	header := fmt.Sprintf(
		"═══════════════════════════════════════════════════════\n"+
			" AI Toolkit — %s 프로세스 로그\n"+
			"═══════════════════════════════════════════════════════\n"+
			" 시작 시각  : %s\n"+
			" 프로바이더 : %s\n"+
			" 티켓 키    : %s\n"+
			" 프롬프트   : %s\n"+
			"═══════════════════════════════════════════════════════\n\n",
		strings.ToUpper(sl.providerName),
		sl.startTime.Format("2006-01-02 15:04:05"),
		sl.providerName,
		sl.ticketKey,
		prompt,
	)
	sl.logFile.WriteString(header)
}

// ProcessStream 은 AI CLI의 stdout을 실시간으로 읽고 파싱한다.
// reader에서 줄 단위로 JSON을 읽어 로그 파일에 기록하고, 주요 이벤트를 콘솔에 출력한다.
// reader가 EOF에 도달하면 (프로세스 종료) 요약 통계를 출력하고 반환한다.
//
// 프로바이더에 따라 파싱 방식이 다르다:
//   - Claude (supportsStreamParsing=true): system/assistant/result 이벤트 구조화 파싱
//   - Copilot (supportsStreamParsing=false): raw JSONL 로깅 + 기본 이벤트 감지
func (sl *StreamLogger) ProcessStream(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	// AI CLI 출력은 한 줄이 매우 길 수 있으므로 (도구 결과 등) 버퍼 크기를 넉넉하게 설정
	scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024) // 최대 10MB/줄

	for scanner.Scan() {
		line := scanner.Bytes()

		// 원본 줄을 로그 파일에 그대로 기록 (raw 보존)
		sl.logFile.Write(line)
		sl.logFile.Write([]byte("\n"))

		if sl.supportsStreamParsing {
			// Claude: 구조화된 이벤트 파싱 (system, assistant, result)
			sl.parseLine(line)
		} else {
			// Copilot: raw JSONL 로깅 — JSON이면 기본 이벤트 감지, 아니면 텍스트로 출력
			sl.parseRawLine(line)
		}
	}

	if err := scanner.Err(); err != nil {
		logging.Error("[%s] 스트림 읽기 오류: %v", sl.ticketKey, err)
	}

	// 요약 출력은 cmd.Wait()/후처리 검증까지 끝난 뒤 runner가 호출한다.
}

// parseLine 은 Claude의 stream-json 한 줄을 파싱하여 이벤트 타입에 따라 적절한 핸들러를 호출한다.
func (sl *StreamLogger) parseLine(line []byte) {
	var event map[string]interface{}
	if err := json.Unmarshal(line, &event); err != nil {
		// JSON이 아닌 줄은 무시 (claude가 간혹 plain text를 출력할 수 있음)
		return
	}

	eventType, _ := event["type"].(string)

	switch eventType {
	case "system":
		sl.handleSystemEvent(event)
	case "assistant":
		sl.handleAssistantEvent(event)
	case "result":
		sl.handleResultEvent(event)
	default:
		// 알 수 없는 이벤트 타입은 DEBUG로 기록
		if eventType != "" {
			logging.Debug("[%s] 이벤트: type=%s", sl.ticketKey, eventType)
		}
	}
}

// parseRawLine 은 Copilot/Codex CLI의 JSONL 출력을 기본적으로 파싱한다.
//
// Copilot CLI는 내부 모델 종류(OpenAI 계열, Claude 계열 등)와 무관하게
// 항상 자체 JSONL 포맷으로 정규화하여 출력하므로, Codex CLI와 동일한 파서를 공유한다.
// 이 설계 덕분에 --provider copilot --model claude-opus-4 처럼 Claude 모델을 선택해도
// MCP 도구 호출 감지가 동일하게 동작한다.
//
//  1. JSON 파싱이 가능하면 parseCodexLine(codex/copilot)
//  2. JSON이 아닌 줄은 plain text로 콘솔에 출력
//  3. 모든 줄은 로그 파일에 raw로 기록 (호출 전에 이미 기록됨)
func (sl *StreamLogger) parseRawLine(line []byte) {
	// 빈 줄은 무시
	if len(line) == 0 {
		return
	}

	// JSON 파싱 시도
	var event map[string]interface{}
	if err := json.Unmarshal(line, &event); err != nil {
		// JSON이 아닌 줄 — plain text로 콘솔에 출력
		text := string(line)
		const maxPreviewLen = 300
		if len(text) > maxPreviewLen {
			logging.Info("[%s] 📄 %s...", sl.ticketKey, text[:maxPreviewLen])
		} else {
			logging.Info("[%s] 📄 %s", sl.ticketKey, text)
		}
		return
	}

	// Copilot CLI는 자체 JSONL 이벤트 포맷을 사용한다 (tool.execution_start/complete, assistant.message 등).
	// Codex CLI도 별도 JSONL 포맷을 사용하며, 두 프로바이더는 서로 다른 파서를 사용한다.
	if sl.providerName == provider.ProviderCopilot {
		sl.parseCopilotLine(event)
		return
	}
	if sl.providerName == provider.ProviderCodex {
		sl.parseCodexLine(event)
		return
	}

	// JSON 이벤트에서 기본적인 정보 추출 및 로깅
	// Copilot의 JSONL 스키마에 맞게 향후 확장 가능한 구조

	// "type" 필드가 있으면 이벤트 타입 로깅
	if eventType, ok := event["type"].(string); ok && eventType != "" {
		logging.Debug("[%s] [copilot] 이벤트: type=%s", sl.ticketKey, eventType)
	}

	// "role" 필드가 있으면 (assistant/user/system 등) 대화 턴 추적
	if role, ok := event["role"].(string); ok && role != "" {
		sl.stats.NumTurns++
		logging.Debug("[%s] [copilot] 메시지: role=%s", sl.ticketKey, role)
	}

	// "content" 필드가 문자열이면 텍스트 응답으로 간주
	if content, ok := event["content"].(string); ok && content != "" {
		sl.stats.TextBlocks++
		const maxPreviewLen = 200
		if len(content) > maxPreviewLen {
			logging.Info("[%s] 📝 응답: %s...", sl.ticketKey, content[:maxPreviewLen])
		} else {
			logging.Info("[%s] 📝 응답: %s", sl.ticketKey, content)
		}
	}

	// "tool" 또는 "name" 필드로 도구 호출 감지
	if toolName, ok := event["tool"].(string); ok && toolName != "" {
		normalizedToolName := normalizeToolName(toolName)
		sl.recordToolAttempt(normalizedToolName)
		sl.recordToolSuccess(normalizedToolName)
		logging.Info("[%s] 🔧 도구 호출 #%d: %s", sl.ticketKey, sl.stats.ToolUseCount, toolName)
	} else if name, ok := event["name"].(string); ok && name != "" {
		// "name" 필드가 도구 이름을 나타내는 경우
		if _, hasInput := event["input"]; hasInput {
			normalizedToolName := normalizeToolName(name)
			sl.recordToolAttempt(normalizedToolName)
			sl.recordToolSuccess(normalizedToolName)
			logging.Info("[%s] 🔧 도구 호출 #%d: %s", sl.ticketKey, sl.stats.ToolUseCount, name)
		}
	}

	// "error" 필드로 에러 감지
	if errMsg, ok := event["error"].(string); ok && errMsg != "" {
		sl.stats.ErrorMessage = errMsg
		sl.stats.Result = "error"
		logging.Error("[%s] ❌ 에러: %s", sl.ticketKey, errMsg)
	}

	// "usage" 필드로 토큰 사용량 감지 (Copilot도 유사한 구조일 수 있음)
	if usage, ok := event["usage"].(map[string]interface{}); ok {
		if input, ok := usage["input_tokens"].(float64); ok {
			sl.stats.InputTokens = int(input)
		}
		if cachedInput, ok := usage["cached_input_tokens"].(float64); ok {
			sl.stats.CachedInputTokens = int(cachedInput)
		}
		if output, ok := usage["output_tokens"].(float64); ok {
			sl.stats.OutputTokens = int(output)
		}
		if reasoningOutput, ok := usage["reasoning_output_tokens"].(float64); ok {
			sl.stats.ReasoningOutputTokens = int(reasoningOutput)
		}
	}
}

// parseCopilotLine 은 Copilot CLI의 JSONL 이벤트를 파싱하여 의미있는 이벤트만 콘솔에 출력한다.
//
// Copilot CLI는 Codex CLI와 완전히 다른 이벤트 스키마를 사용한다.
// 핵심 이벤트:
//   - tool.execution_start: 도구 실행 시작 (toolCallId + toolName 캐시)
//   - tool.execution_complete: 도구 실행 완료 (성공/실패 기록)
//   - assistant.message: 텍스트 응답 + 도구 요청 요약
//   - assistant.turn_start: 대화 턴 시작
//   - subagent.started/completed: 서브에이전트 라이프사이클
//   - result: 최종 결과 및 코드 변경 통계
//   - session.mcp_server_status_changed: MCP 서버 연결 상태
//
// 무시하는 이벤트 (너무 잦거나 의미없음):
//   - assistant.message_delta (스트리밍 조각, 수천 회)
//   - assistant.reasoning_delta (추론 스트리밍, 수천 회)
//   - assistant.reasoning (암호화된 불투명 값)
//   - assistant.message_start (완전한 메시지 시작 알림만)
//   - tool.execution_partial_result (중간 결과, 수십 회)
//   - session.background_tasks_changed (내부 태스크 상태, 수백 회)
//   - session.mcp_servers_loaded, session.skills_loaded, session.tools_updated (초기화)
func (sl *StreamLogger) parseCopilotLine(event map[string]interface{}) {
	eventType, _ := event["type"].(string)

	// data 필드는 Copilot 이벤트의 핵심 페이로드를 담는다.
	data, _ := event["data"].(map[string]interface{})

	switch eventType {
	case "tool.execution_start":
		sl.handleCopilotToolStart(data)
	case "tool.execution_complete":
		sl.handleCopilotToolComplete(data)
	case "assistant.message":
		sl.handleCopilotAssistantMessage(data)
	case "assistant.turn_start":
		sl.handleCopilotTurnStart(data)
	case "subagent.started":
		sl.handleCopilotSubagentStarted(data)
	case "subagent.completed":
		sl.handleCopilotSubagentCompleted(data)
	case "result":
		// Copilot result 이벤트는 data 필드 없이 최상위에 직접 필드를 가진다.
		sl.handleCopilotResult(event)
	case "session.mcp_server_status_changed":
		sl.handleCopilotMCPServerStatus(data)

	// ─── 고빈도 노이즈 이벤트: 파일에만 기록되고 콘솔 출력 없이 무시 ───
	case "assistant.message_delta",
		"assistant.reasoning_delta",
		"assistant.reasoning",
		"assistant.message_start",
		"assistant.turn_end",
		"tool.execution_partial_result",
		"session.background_tasks_changed",
		"session.mcp_servers_loaded",
		"session.skills_loaded",
		"session.tools_updated",
		"user.message":
		// raw 로그 파일에는 기록되므로 별도 처리 불필요
	default:
		if eventType != "" {
			logging.Debug("[%s] [copilot] 이벤트: type=%s", sl.ticketKey, eventType)
		}
	}
}

// handleCopilotToolStart 는 tool.execution_start 이벤트를 처리한다.
// toolCallId → toolName 매핑을 pendingCopilotTools에 저장하고
// 어떤 도구가 시작됐는지 콘솔에 출력한다.
func (sl *StreamLogger) handleCopilotToolStart(data map[string]interface{}) {
	if data == nil {
		return
	}
	toolCallID, _ := data["toolCallId"].(string)
	toolName, _ := data["toolName"].(string)
	if toolName == "" {
		return
	}

	// toolCallId → toolName 매핑 저장 (tool.execution_complete 이벤트에서 조회)
	if toolCallID != "" {
		sl.pendingCopilotTools[toolCallID] = toolName
	}

	// MCP 도구인 경우 서버명과 실제 도구명을 구분하여 표시
	mcpServerName, _ := data["mcpServerName"].(string)
	mcpToolName, _ := data["mcpToolName"].(string)
	turnID, _ := data["turnId"].(string)

	// 도구 인자 중 핵심 정보만 요약 (파일 경로, 명령어, 티켓 키 등)
	argsSummary := summarizeCopilotToolArgs(toolName, data["arguments"])

	if mcpServerName != "" && mcpToolName != "" {
		// MCP 도구 호출
		logging.Info("[%s] 🔧 [T%s] MCP 도구 시작: %s.%s%s",
			sl.ticketKey, turnID, mcpServerName, mcpToolName, argsSummary)
	} else {
		// 내장 도구 호출 (bash, view, edit 등)
		logging.Info("[%s] 🔧 [T%s] 도구 시작: %s%s",
			sl.ticketKey, turnID, toolName, argsSummary)
	}
}

// handleCopilotToolComplete 는 tool.execution_complete 이벤트를 처리한다.
// pendingCopilotTools에서 toolName을 조회하여 성공/실패 여부를 기록한다.
func (sl *StreamLogger) handleCopilotToolComplete(data map[string]interface{}) {
	if data == nil {
		return
	}
	toolCallID, _ := data["toolCallId"].(string)
	success, _ := data["success"].(bool)

	// toolCallId로 toolName 조회 후 맵에서 제거 (메모리 누수 방지)
	toolName := ""
	if toolCallID != "" {
		toolName = sl.pendingCopilotTools[toolCallID]
		delete(sl.pendingCopilotTools, toolCallID)
	}
	if toolName == "" {
		return
	}

	normalizedToolName := normalizeToolName(toolName)
	sl.recordToolAttempt(normalizedToolName)

	if success {
		sl.recordToolSuccess(normalizedToolName)
		// 도구 완료 로그는 DEBUG — 시작 로그와 중복되므로 조용히 기록
		logging.Debug("[%s] ✓ 도구 완료: %s (#%d)", sl.ticketKey, toolName, sl.stats.ToolUseCount)
	} else {
		// 실패한 경우 에러 메시지 추출
		// Copilot CLI는 도구 실패를 두 가지 형태로 전달한다:
		// 1) data["result"]["content"] — MCP 도구 오류 응답 (isError: true)
		// 2) data["error"]["message"] — 내장 도구(rg, bash 등) 실행 오류
		// 두 필드를 모두 확인하여 실제 오류 내용을 진단 메시지에 포함한다.
		errMsg := ""
		if result, ok := data["result"].(map[string]interface{}); ok {
			errMsg, _ = result["content"].(string)
		}
		if errMsg == "" {
			// data["error"]["message"] 필드도 확인 (내장 도구 실행 오류)
			if errData, ok := data["error"].(map[string]interface{}); ok {
				errMsg, _ = errData["message"].(string)
			}
		}
		if errMsg == "" {
			errMsg = "도구 실행 실패"
		}
		// 에러 메시지가 너무 길면 앞부분만
		const maxErrLen = 120
		if len(errMsg) > maxErrLen {
			errMsg = errMsg[:maxErrLen] + "..."
		}
		sl.recordToolFailure(normalizedToolName, errMsg)
		logging.Error("[%s] ❌ 도구 실패: %s — %s", sl.ticketKey, toolName, errMsg)
	}
}

// handleCopilotAssistantMessage 는 assistant.message 이벤트를 처리한다.
// content가 있을 때만 콘솔에 표시 (도구 요청만 있는 메시지는 도구 로그로 충분).
func (sl *StreamLogger) handleCopilotAssistantMessage(data map[string]interface{}) {
	if data == nil {
		return
	}
	content, _ := data["content"].(string)
	content = strings.TrimSpace(content)
	if content == "" {
		return
	}

	sl.stats.TextBlocks++
	// 텍스트가 너무 길면 앞부분만 출력 (전체는 로그 파일에 기록됨)
	const maxPreviewLen = 200
	if len(content) > maxPreviewLen {
		logging.Info("[%s] 💬 응답: %s...", sl.ticketKey, content[:maxPreviewLen])
	} else {
		logging.Info("[%s] 💬 응답: %s", sl.ticketKey, content)
	}
}

// handleCopilotTurnStart 는 assistant.turn_start 이벤트에서 턴 수를 집계한다.
func (sl *StreamLogger) handleCopilotTurnStart(data map[string]interface{}) {
	sl.stats.NumTurns++
	if data == nil {
		return
	}
	turnID, _ := data["turnId"].(string)
	if turnID != "" {
		logging.Info("[%s] 💭 턴 %s 시작", sl.ticketKey, turnID)
	}
}

// handleCopilotSubagentStarted 는 서브에이전트 시작 이벤트를 처리한다.
func (sl *StreamLogger) handleCopilotSubagentStarted(data map[string]interface{}) {
	if data == nil {
		return
	}
	agentName, _ := data["agentName"].(string)
	if agentName == "" {
		agentName = "(unknown)"
	}
	logging.Info("[%s] 🤖 서브에이전트 시작: %s", sl.ticketKey, agentName)
}

// handleCopilotSubagentCompleted 는 서브에이전트 완료 이벤트를 처리한다.
func (sl *StreamLogger) handleCopilotSubagentCompleted(data map[string]interface{}) {
	if data == nil {
		return
	}
	agentName, _ := data["agentName"].(string)
	if agentName == "" {
		agentName = "(unknown)"
	}
	logging.Info("[%s] 🤖 서브에이전트 완료: %s", sl.ticketKey, agentName)
}

// handleCopilotResult 는 Copilot CLI의 result 이벤트를 처리한다.
// Copilot result 이벤트는 Codex/Claude와 달리 최상위 레벨에 exitCode와 usage 필드를 가진다.
//
// 예시:
//
//	{"type":"result","exitCode":0,"usage":{"premiumRequests":1,"totalApiDurationMs":589017,"codeChanges":{"linesAdded":39,"linesRemoved":25,"filesModified":[...]}}}
func (sl *StreamLogger) handleCopilotResult(event map[string]interface{}) {
	// exitCode 0 = 성공
	if exitCode, ok := event["exitCode"].(float64); ok {
		if exitCode == 0 {
			if sl.stats.Result == "" {
				sl.stats.Result = "success"
			}
		} else {
			sl.stats.Result = "error"
		}
	} else if sl.stats.Result == "" {
		sl.stats.Result = "success"
	}

	// usage 필드에서 Copilot 전용 통계 추출
	usage, ok := event["usage"].(map[string]interface{})
	if !ok {
		return
	}

	if premiumReqs, ok := usage["premiumRequests"].(float64); ok {
		sl.stats.PremiumRequests = int(premiumReqs)
	}
	if durationMs, ok := usage["totalApiDurationMs"].(float64); ok {
		sl.stats.DurationMs = int64(durationMs)
	}

	// 코드 변경 통계
	if codeChanges, ok := usage["codeChanges"].(map[string]interface{}); ok {
		if linesAdded, ok := codeChanges["linesAdded"].(float64); ok {
			sl.stats.CodeLinesAdded = int(linesAdded)
		}
		if linesRemoved, ok := codeChanges["linesRemoved"].(float64); ok {
			sl.stats.CodeLinesRemoved = int(linesRemoved)
		}
		if filesModified, ok := codeChanges["filesModified"].([]interface{}); ok {
			sl.stats.CodeFilesModified = len(filesModified)
		}
	}
}

// handleCopilotMCPServerStatus 는 MCP 서버 연결 상태 변경 이벤트를 처리한다.
func (sl *StreamLogger) handleCopilotMCPServerStatus(data map[string]interface{}) {
	if data == nil {
		return
	}
	serverName, _ := data["serverName"].(string)
	status, _ := data["status"].(string)
	if serverName != "" && status != "" {
		logging.Info("[%s] 🔌 MCP 서버: %s → %s", sl.ticketKey, serverName, status)
	}
}

// summarizeCopilotToolArgs 는 도구 인자에서 핵심 정보만 한 줄 요약으로 만든다.
// bash: command 앞부분, view/edit: path, MCP: 주요 파라미터 키 목록을 반환한다.
func summarizeCopilotToolArgs(toolName string, args interface{}) string {
	argsMap, ok := args.(map[string]interface{})
	if !ok || len(argsMap) == 0 {
		return ""
	}

	switch strings.ToLower(toolName) {
	case "bash":
		if cmd, ok := argsMap["command"].(string); ok && cmd != "" {
			const maxCmdLen = 80
			cmd = strings.TrimSpace(cmd)
			if len(cmd) > maxCmdLen {
				return fmt.Sprintf(" → %s...", cmd[:maxCmdLen])
			}
			return fmt.Sprintf(" → %s", cmd)
		}
	case "view", "edit", "write", "create", "multiedit":
		if path, ok := argsMap["path"].(string); ok && path != "" {
			return fmt.Sprintf(" → %s", path)
		}
		if path, ok := argsMap["file_path"].(string); ok && path != "" {
			return fmt.Sprintf(" → %s", path)
		}
	case "skill":
		if skillName, ok := argsMap["skill"].(string); ok && skillName != "" {
			return fmt.Sprintf(" → %s", skillName)
		}
	default:
		// MCP 도구 등 — 인자 키 목록만 요약
		keys := make([]string, 0, len(argsMap))
		for k := range argsMap {
			keys = append(keys, k)
		}
		if len(keys) > 0 {
			return fmt.Sprintf(" {%s}", strings.Join(keys, ", "))
		}
	}
	return ""
}

// parseCodexLine 은 Codex CLI의 JSONL 이벤트를 구조적으로 해석한다.
//
// Codex CLI 전용 파서 — Copilot CLI는 parseCopilotLine()을 사용한다.
//
// 지원 이벤트 계열:
//   - item.completed/turn.completed: Codex 구형 스키마
//   - assistant.message/assistant.turn_end/result: 신형 통합 스키마 (Codex 전용)
//   - assistant.reasoning: 추론 과정 스트림 (도구 집계 불필요, 로그만 기록)
func (sl *StreamLogger) parseCodexLine(event map[string]interface{}) {
	eventType, _ := event["type"].(string)

	switch eventType {
	case "thread.started":
		if threadID, ok := event["thread_id"].(string); ok {
			sl.stats.ThreadID = threadID
			logging.Info("[%s] [%s] 스레드 시작: thread_id=%s", sl.ticketKey, sl.providerName, threadID)
		}
	case "item.completed":
		sl.handleCodexCompletedItem(event)
	case "turn.completed":
		sl.handleCodexTurnCompleted(event)
	case "turn.failed":
		sl.stats.Result = "error"
		if message, ok := event["message"].(string); ok && message != "" {
			sl.stats.ErrorMessage = message
		}
	case "assistant.reasoning":
		// 추론(thinking) 스트림 이벤트 — AI 내부 추론 과정을 나타내며 도구 집계와 무관하다.
		// Copilot CLI(OpenAI o-series 추론 모델)와 Codex CLI 모두 이 이벤트를 출력할 수 있다.
		if text, ok := event["text"].(string); ok && text != "" {
			const maxPreviewLen = 100
			if len(text) > maxPreviewLen {
				logging.Debug("[%s] [%s] 추론: %s...", sl.ticketKey, sl.providerName, text[:maxPreviewLen])
			} else {
				logging.Debug("[%s] [%s] 추론: %s", sl.ticketKey, sl.providerName, text)
			}
		} else {
			logging.Debug("[%s] [%s] 이벤트: type=%s", sl.ticketKey, sl.providerName, eventType)
		}
	case "assistant.message":
		sl.handleCodexAssistantMessage(event)
	case "assistant.message_delta":
		sl.handleCodexAssistantMessageDelta(event)
	case "assistant.turn_end":
		sl.handleCodexAssistantTurnEnd(event)
	case "result":
		sl.handleCodexResult(event)
	default:
		if eventType != "" {
			logging.Debug("[%s] [%s] 이벤트: type=%s", sl.ticketKey, sl.providerName, eventType)
		}
	}
}

// handleCodexCompletedItem 은 Codex의 완료된 item 하나를 집계한다.
// item.started는 진행 중 상태라 중복 집계를 피하기 위해 item.completed만 authoritative source로 사용한다.
func (sl *StreamLogger) handleCodexCompletedItem(event map[string]interface{}) {
	item, ok := event["item"].(map[string]interface{})
	if !ok {
		return
	}

	itemType, _ := item["type"].(string)
	switch itemType {
	case "agent_message":
		if text, ok := item["text"].(string); ok && text != "" {
			sl.stats.TextBlocks++
			const maxPreviewLen = 200
			if len(text) > maxPreviewLen {
				logging.Info("[%s] 📝 응답: %s...", sl.ticketKey, text[:maxPreviewLen])
			} else {
				logging.Info("[%s] 📝 응답: %s", sl.ticketKey, text)
			}
		}
	case "mcp_tool_call":
		sl.handleCodexMCPToolCall(item)
	case "command_execution":
		sl.handleCodexCommandExecution(item)
	case "web_search":
		sl.handleCodexWebSearch(item)
	case "reasoning":
		if text, ok := item["text"].(string); ok && text != "" {
			logging.Debug("[%s] [%s] 추론 요약: %s", sl.ticketKey, sl.providerName, text)
		}
	default:
		if itemType != "" {
			logging.Debug("[%s] [%s] item.completed: type=%s", sl.ticketKey, sl.providerName, itemType)
		}
	}
}

// handleCodexMCPToolCall 은 Codex의 MCP 도구 호출 완료 이벤트를 처리한다.
// 계획/완료 모드 후처리 검증이 이 집계를 사용하므로 성공/실패 상태를 모두 기록한다.
func (sl *StreamLogger) handleCodexMCPToolCall(item map[string]interface{}) {
	serverName, _ := item["server"].(string)
	toolName, _ := item["tool"].(string)
	status, _ := item["status"].(string)
	normalizedToolName := normalizeToolName(toolName)
	eventID := stringField(item, "id")

	if !sl.recordToolAttemptOnce(eventID, normalizedToolName) {
		return
	}
	logging.Info("[%s] 🔧 MCP 도구 호출 #%d: %s.%s (%s)",
		sl.ticketKey,
		sl.stats.ToolUseCount,
		serverName,
		toolName,
		status,
	)

	switch status {
	case "completed", "success":
		sl.recordToolSuccess(normalizedToolName)
	case "failed", "cancelled", "aborted":
		errorMessage := "MCP tool call failed"
		if errorBody, ok := item["error"].(map[string]interface{}); ok {
			if message, ok := errorBody["message"].(string); ok && message != "" {
				errorMessage = message
			}
		}
		sl.recordToolFailure(normalizedToolName, errorMessage)
		logging.Error("[%s] ❌ MCP 도구 실패: %s.%s — %s",
			sl.ticketKey,
			serverName,
			toolName,
			errorMessage,
		)
	default:
		// status 미제공 스키마도 있을 수 있으므로 시도 횟수만 남기고 성공 여부는 미판단으로 둔다.
	}
}

// handleCodexAssistantMessage 는 Codex 일부 버전의 assistant.message 이벤트를 처리한다.
// 이 이벤트는 최종 assistant 메시지 안에 MCP tool call 구조를 포함할 수 있어,
// item.completed 이벤트가 없어도 필수 MCP 도구 호출 여부를 판별할 수 있게 한다.
func (sl *StreamLogger) handleCodexAssistantMessage(event map[string]interface{}) {
	sl.recordCodexAssistantText(event)
	sl.recordCodexToolCallsFromValue(event, true)
}

// handleCodexAssistantMessageDelta 는 스트리밍 중간 delta 이벤트를 처리한다.
// delta는 같은 도구 호출 조각이 여러 번 올 수 있으므로, 상태 없는 tool_use는 성공으로 보지 않는다.
func (sl *StreamLogger) handleCodexAssistantMessageDelta(event map[string]interface{}) {
	sl.recordCodexToolCallsFromValue(event, false)
}

// handleCodexAssistantTurnEnd 는 assistant.turn_end 계열 이벤트에서 턴 완료를 기록한다.
func (sl *StreamLogger) handleCodexAssistantTurnEnd(event map[string]interface{}) {
	sl.stats.NumTurns++
	if sl.stats.Result == "" {
		sl.stats.Result = "success"
	}
	sl.applyUsageFromEvent(event)
}

// handleCodexResult 는 result 계열 이벤트에서 최종 상태와 사용량을 기록한다.
func (sl *StreamLogger) handleCodexResult(event map[string]interface{}) {
	if result, ok := event["subtype"].(string); ok && result != "" {
		sl.stats.Result = result
	} else if result, ok := event["result"].(string); ok && result != "" {
		sl.stats.Result = result
	} else if sl.stats.Result == "" {
		sl.stats.Result = "success"
	}

	if errMsg, ok := event["error"].(string); ok && errMsg != "" {
		sl.stats.ErrorMessage = errMsg
		sl.stats.Result = "error"
	}
	if message, ok := event["message"].(string); ok && message != "" && sl.stats.Result == "error" {
		sl.stats.ErrorMessage = message
	}
	sl.applyUsageFromEvent(event)
}

// recordCodexAssistantText 는 assistant.message의 최종 텍스트 응답만 집계한다.
// delta 이벤트는 조각 단위라 텍스트 블록 수를 부풀릴 수 있으므로 여기서 처리하지 않는다.
func (sl *StreamLogger) recordCodexAssistantText(event map[string]interface{}) {
	for _, text := range collectTextValues(event) {
		if text == "" {
			continue
		}
		sl.stats.TextBlocks++
		const maxPreviewLen = 200
		if len(text) > maxPreviewLen {
			logging.Info("[%s] 📝 응답: %s...", sl.ticketKey, text[:maxPreviewLen])
		} else {
			logging.Info("[%s] 📝 응답: %s", sl.ticketKey, text)
		}
	}
}

// recordCodexToolCallsFromValue 는 assistant.message 계열의 다양한 tool call JSON shape를 재귀적으로 탐색한다.
// 일반 텍스트에 도구명이 언급된 것만으로는 성공 처리하지 않고, tool/name + input/status/server 같은 구조적 단서가 있을 때만 기록한다.
func (sl *StreamLogger) recordCodexToolCallsFromValue(value interface{}, allowStatuslessSuccess bool) {
	switch typed := value.(type) {
	case map[string]interface{}:
		if sl.recordCodexToolCallFromMap(typed, allowStatuslessSuccess) {
			return
		}
		for _, nested := range typed {
			sl.recordCodexToolCallsFromValue(nested, allowStatuslessSuccess)
		}
	case []interface{}:
		for _, nested := range typed {
			sl.recordCodexToolCallsFromValue(nested, allowStatuslessSuccess)
		}
	}
}

// recordCodexToolCallFromMap 은 단일 JSON object가 도구 호출 구조인지 판별하고 집계한다.
func (sl *StreamLogger) recordCodexToolCallFromMap(item map[string]interface{}, allowStatuslessSuccess bool) bool {
	toolName := toolNameFromMap(item)
	if toolName == "" || !hasToolCallSignal(item) {
		return false
	}

	normalizedToolName := normalizeToolName(toolName)
	status := normalizedStatus(stringField(item, "status"))
	if !allowStatuslessSuccess && !isTerminalToolStatus(status) {
		return true
	}

	eventID := firstNonEmptyString(
		stringField(item, "id"),
		stringField(item, "call_id"),
		stringField(item, "tool_call_id"),
		stringField(item, "item_id"),
	)
	if !sl.recordToolAttemptOnce(eventID, normalizedToolName) {
		return true
	}

	serverName := stringField(item, "server")
	logging.Info("[%s] 🔧 MCP 도구 호출 #%d: %s%s (%s)",
		sl.ticketKey,
		sl.stats.ToolUseCount,
		formatServerPrefix(serverName),
		toolName,
		status,
	)

	switch status {
	case "failed", "cancelled", "aborted", "error":
		errorMessage := errorMessageFromMap(item)
		sl.recordToolFailure(normalizedToolName, errorMessage)
		logging.Error("[%s] ❌ MCP 도구 실패: %s%s — %s",
			sl.ticketKey,
			formatServerPrefix(serverName),
			toolName,
			errorMessage,
		)
	case "completed", "success":
		sl.recordToolSuccess(normalizedToolName)
	case "":
		if allowStatuslessSuccess {
			sl.recordToolSuccess(normalizedToolName)
		}
	default:
		if allowStatuslessSuccess {
			sl.recordToolSuccess(normalizedToolName)
		}
	}
	return true
}

// handleCodexCommandExecution 은 셸 명령 실행 결과를 Codex 도구 호출로 집계한다.
func (sl *StreamLogger) handleCodexCommandExecution(item map[string]interface{}) {
	sl.recordToolAttempt("command_execution")

	command, _ := item["command"].(string)
	status, _ := item["status"].(string)
	if command == "" {
		command = "(command omitted)"
	}
	logging.Info("[%s] 🔧 명령 실행 #%d (%s): %s", sl.ticketKey, sl.stats.ToolUseCount, status, command)

	if status == "completed" || status == "success" {
		sl.recordToolSuccess("command_execution")
		return
	}

	if status == "failed" {
		output, _ := item["aggregated_output"].(string)
		if output == "" {
			output = "command execution failed"
		}
		sl.recordToolFailure("command_execution", output)
		logging.Error("[%s] ❌ 명령 실행 실패: %s", sl.ticketKey, output)
	}
}

// handleCodexWebSearch 는 Codex의 web_search item을 집계한다.
func (sl *StreamLogger) handleCodexWebSearch(item map[string]interface{}) {
	sl.recordToolAttempt("web_search")
	sl.recordToolSuccess("web_search")

	query, _ := item["query"].(string)
	if query == "" {
		query = "(empty query)"
	}
	logging.Info("[%s] 🔧 웹 검색 #%d: %s", sl.ticketKey, sl.stats.ToolUseCount, query)
}

// handleCodexTurnCompleted 는 Codex의 turn.completed 이벤트에서 토큰 사용량과 turn 완료 상태를 기록한다.
func (sl *StreamLogger) handleCodexTurnCompleted(event map[string]interface{}) {
	sl.stats.NumTurns++
	if sl.stats.Result == "" {
		sl.stats.Result = "success"
	}

	sl.applyUsageFromEvent(event)
}

// handleSystemEvent 는 시스템 이벤트를 처리한다.
// 주로 세션 초기화(init) 시 세션 ID와 사용 가능한 도구 수를 로깅한다.
func (sl *StreamLogger) handleSystemEvent(event map[string]interface{}) {
	subtype, _ := event["subtype"].(string)

	switch subtype {
	case "init":
		// 세션 ID 기록
		if sessionID, ok := event["session_id"].(string); ok {
			sl.stats.SessionID = sessionID
			logging.Info("[%s] 세션 시작: session_id=%s", sl.ticketKey, sessionID)
		}

		// 사용 가능한 도구 수 로깅
		if tools, ok := event["tools"].([]interface{}); ok {
			logging.Info("[%s] 사용 가능한 도구: %d개", sl.ticketKey, len(tools))
		}

	default:
		if subtype != "" {
			logging.Debug("[%s] 시스템 이벤트: subtype=%s", sl.ticketKey, subtype)
		}
	}
}

// handleAssistantEvent 는 어시스턴트 응답 이벤트를 처리한다.
// content 배열 내의 text 블록과 tool_use 블록을 각각 로깅한다.
func (sl *StreamLogger) handleAssistantEvent(event map[string]interface{}) {
	message, ok := event["message"].(map[string]interface{})
	if !ok {
		return
	}

	content, ok := message["content"].([]interface{})
	if !ok {
		return
	}

	for _, block := range content {
		blockMap, ok := block.(map[string]interface{})
		if !ok {
			continue
		}

		blockType, _ := blockMap["type"].(string)
		switch blockType {
		case "text":
			sl.handleTextBlock(blockMap)
		case "tool_use":
			sl.handleToolUseBlock(blockMap)
		}
	}
}

// handleTextBlock 은 텍스트 응답 블록을 처리한다.
// 긴 텍스트는 앞부분만 콘솔에 출력하여 로그 가독성을 유지한다.
// 복구 메커니즘을 위해 마지막 텍스트 내용을 lastTextContent에 저장한다.
func (sl *StreamLogger) handleTextBlock(block map[string]interface{}) {
	text, _ := block["text"].(string)
	if text == "" {
		return
	}

	sl.stats.TextBlocks++
	// 마지막 텍스트 응답을 보관해 둔다.
	// run 모드에서 AI가 complete_ticket 대신 텍스트로 마무리했을 때
	// manager.go의 lazy retry가 이 내용을 complete_ticket body로 사용한다.
	sl.lastTextContent = text

	// 텍스트가 너무 길면 앞부분만 콘솔에 출력 (전체는 로그 파일에 기록됨)
	const maxPreviewLen = 200
	if len(text) > maxPreviewLen {
		logging.Info("[%s] 📝 응답 텍스트 (%d자): %s...", sl.ticketKey, len(text), text[:maxPreviewLen])
	} else {
		logging.Info("[%s] 📝 응답 텍스트: %s", sl.ticketKey, text)
	}
}

// LastTextContent 는 AI가 마지막으로 출력한 텍스트 블록의 내용을 반환한다.
// run 모드에서 complete_ticket 미호출 시 복구 body로 활용된다.
// 텍스트 응답이 없었으면 빈 문자열을 반환한다.
func (sl *StreamLogger) LastTextContent() string {
	return sl.lastTextContent
}

// handleToolUseBlock 은 도구 호출 블록을 처리한다.
// 도구 이름과 주요 입력 파라미터를 콘솔에 요약 출력한다.
func (sl *StreamLogger) handleToolUseBlock(block map[string]interface{}) {
	toolName, _ := block["name"].(string)
	if toolName == "" {
		return
	}

	normalizedToolName := normalizeToolName(toolName)
	sl.recordToolAttempt(normalizedToolName)
	// Claude stream-json에서는 tool_use 이후 성공/실패 상태가 별도 노출되지 않으므로
	// "호출이 관찰되었다"는 사실 자체를 성공 기준으로 사용한다.
	sl.recordToolSuccess(normalizedToolName)
	logging.Info("[%s] 🔧 도구 호출 #%d: %s", sl.ticketKey, sl.stats.ToolUseCount, toolName)

	// 도구별 주요 입력 파라미터 요약 로깅
	if input, ok := block["input"].(map[string]interface{}); ok {
		sl.logToolInput(toolName, input)
	}
}

// logToolInput 은 도구 호출의 주요 입력 파라미터를 요약 로깅한다.
// 각 도구 타입별로 가장 유의미한 파라미터만 추출하여 콘솔에 출력한다.
func (sl *StreamLogger) logToolInput(toolName string, input map[string]interface{}) {
	switch toolName {
	case "Read":
		if path, ok := input["file_path"].(string); ok {
			logging.Debug("[%s]   → 파일 읽기: %s", sl.ticketKey, path)
		}
	case "Write":
		if path, ok := input["file_path"].(string); ok {
			logging.Debug("[%s]   → 파일 쓰기: %s", sl.ticketKey, path)
		}
	case "Edit":
		if path, ok := input["file_path"].(string); ok {
			logging.Debug("[%s]   → 파일 편집: %s", sl.ticketKey, path)
		}
	case "Bash":
		if cmd, ok := input["command"].(string); ok {
			// 명령이 너무 길면 앞부분만 출력
			const maxCmdLen = 100
			if len(cmd) > maxCmdLen {
				logging.Debug("[%s]   → 명령 실행: %s...", sl.ticketKey, cmd[:maxCmdLen])
			} else {
				logging.Debug("[%s]   → 명령 실행: %s", sl.ticketKey, cmd)
			}
		}
	case "MultiEdit":
		if path, ok := input["file_path"].(string); ok {
			logging.Debug("[%s]   → 다중 편집: %s", sl.ticketKey, path)
		}
	default:
		// MCP 도구 등 — 입력 키 목록만 요약 출력
		logging.Debug("[%s]   → %s 파라미터: %s", sl.ticketKey, toolName, summarizeMapKeys(input))
	}
}

// handleResultEvent 는 프로세스 완료(result) 이벤트를 처리한다.
// 최종 결과, 비용, 토큰 사용량 등 통계를 수집한다.
// result.subtype == "error" 인 경우에는 콘솔에 즉시 에러 로그를 출력한다.
// (이 로그는 이후 MarkValidationError가 덮어쓰기 전에 기록되므로 원인 파악에 필수적이다)
func (sl *StreamLogger) handleResultEvent(event map[string]interface{}) {
	// 결과 상태 (success / error)
	sl.stats.Result, _ = event["subtype"].(string)

	// 비용 정보
	if costUSD, ok := event["cost_usd"].(float64); ok {
		sl.stats.CostUSD = costUSD
	}

	// claude가 보고한 실행 시간
	if durationMs, ok := event["duration_ms"].(float64); ok {
		sl.stats.DurationMs = int64(durationMs)
	}

	// 대화 턴 수
	if numTurns, ok := event["num_turns"].(float64); ok {
		sl.stats.NumTurns = int(numTurns)
	}

	// 토큰 사용량 추출
	if usage, ok := event["usage"].(map[string]interface{}); ok {
		if input, ok := usage["input_tokens"].(float64); ok {
			sl.stats.InputTokens = int(input)
		}
		if cachedInput, ok := usage["cached_input_tokens"].(float64); ok {
			sl.stats.CachedInputTokens = int(cachedInput)
		}
		if output, ok := usage["output_tokens"].(float64); ok {
			sl.stats.OutputTokens = int(output)
		}
		if reasoningOutput, ok := usage["reasoning_output_tokens"].(float64); ok {
			sl.stats.ReasoningOutputTokens = int(reasoningOutput)
		}
	}

	// 에러 메시지 (result.subtype == "error" 인 경우)
	// 즉시 콘솔에 출력해 두지 않으면 MarkValidationError가 덮어써서 요약 로그에서 원인이 사라진다.
	if errMsg, ok := event["error"].(string); ok {
		sl.stats.ErrorMessage = errMsg
	}
	if sl.stats.Result == "error" {
		errDisplay := sl.stats.ErrorMessage
		if errDisplay == "" {
			errDisplay = "(에러 메시지 없음)"
		}
		// 이 로그는 ValidateCompletion/MarkValidationError 호출 전에 남겨지므로
		// 로그 파일에서 Claude 측 오류를 항상 추적할 수 있다.
		logging.Error("[%s] Claude 결과 오류: %s", sl.ticketKey, errDisplay)
	}
}

// logSummary 는 프로세스 완료 후 요약 통계를 콘솔과 로그 파일 양쪽에 출력한다.
func (sl *StreamLogger) logSummary() {
	elapsed := time.Since(sl.startTime)
	tokenSummary := sl.formatTokenSummary()

	// 콘솔에 요약 출력
	logging.Info("[%s] ╔═══════════════════════════════════════╗", sl.ticketKey)
	logging.Info("[%s] ║   프로세스 실행 요약 (%s)          ║", sl.ticketKey, sl.providerName)
	logging.Info("[%s] ╠═══════════════════════════════════════╣", sl.ticketKey)
	logging.Info("[%s] ║ 티켓       : %s", sl.ticketKey, sl.ticketKey)
	logging.Info("[%s] ║ 결과       : %s", sl.ticketKey, sl.resultEmoji())
	logging.Info("[%s] ║ 실행 시간  : %s", sl.ticketKey, elapsed.Round(time.Second))
	logging.Info("[%s] ║ 도구 호출  : %d회", sl.ticketKey, sl.stats.ToolUseCount)
	logging.Info("[%s] ║ 텍스트 응답: %d건", sl.ticketKey, sl.stats.TextBlocks)

	if sl.stats.NumTurns > 0 {
		logging.Info("[%s] ║ 대화 턴    : %d", sl.ticketKey, sl.stats.NumTurns)
	}
	if tokenSummary != "" {
		logging.Info("[%s] ║ 토큰       : %s", sl.ticketKey, tokenSummary)
	}
	if sl.stats.CostUSD > 0 {
		logging.Info("[%s] ║ 비용       : $%.4f", sl.ticketKey, sl.stats.CostUSD)
	}
	// Copilot 전용: 코드 변경 통계 및 프리미엄 요청 수 표시
	if sl.providerName == provider.ProviderCopilot {
		if sl.stats.PremiumRequests > 0 {
			logging.Info("[%s] ║ 프리미엄   : %d회", sl.ticketKey, sl.stats.PremiumRequests)
		}
		if sl.stats.CodeFilesModified > 0 {
			logging.Info("[%s] ║ 코드 변경  : +%d / -%d 라인, %d개 파일",
				sl.ticketKey,
				sl.stats.CodeLinesAdded,
				sl.stats.CodeLinesRemoved,
				sl.stats.CodeFilesModified,
			)
		}
	}
	if sl.stats.ErrorMessage != "" {
		logging.Error("[%s] ║ 에러       : %s", sl.ticketKey, sl.stats.ErrorMessage)
	}

	logging.Info("[%s] ║ 로그 파일  : %s", sl.ticketKey, sl.logFile.Name())
	logging.Info("[%s] ╚═══════════════════════════════════════╝", sl.ticketKey)

	// 로그 파일에도 요약 footer 기록
	sl.writeLogFooter(elapsed)
}

// writeLogFooter 는 로그 파일 하단에 실행 요약 정보를 기록한다.
func (sl *StreamLogger) writeLogFooter(elapsed time.Duration) {
	tokenSummary := sl.formatTokenSummary()
	if tokenSummary == "" {
		tokenSummary = "입력=0, 출력=0 (합계=0)"
	}

	footer := fmt.Sprintf(
		"\n═══════════════════════════════════════════════════════\n"+
			" 프로세스 실행 요약 (%s)\n"+
			"═══════════════════════════════════════════════════════\n"+
			" 종료 시각  : %s\n"+
			" 프로바이더 : %s\n"+
			" 실행 시간  : %s\n"+
			" 결과       : %s\n"+
			" 도구 호출  : %d회\n"+
			" 텍스트 응답: %d건\n"+
			" 대화 턴    : %d\n"+
			" 토큰       : %s\n"+
			" 비용       : $%.4f\n",
		sl.providerName,
		time.Now().Format("2006-01-02 15:04:05"),
		sl.providerName,
		elapsed.Round(time.Second),
		sl.stats.Result,
		sl.stats.ToolUseCount,
		sl.stats.TextBlocks,
		sl.stats.NumTurns,
		tokenSummary,
		sl.stats.CostUSD,
	)

	if sl.stats.ErrorMessage != "" {
		footer += fmt.Sprintf(" 에러       : %s\n", sl.stats.ErrorMessage)
	}

	footer += "═══════════════════════════════════════════════════════\n"
	sl.logFile.WriteString(footer)
}

// LogSummary 는 runner가 stdout 처리, exit code, 후처리 검증까지 끝낸 뒤 호출하는 public wrapper다.
func (sl *StreamLogger) LogSummary() {
	sl.logSummary()
}

// MarkProcessExitError 는 CLI 프로세스 자체가 비정상 종료된 경우 요약 결과를 실패로 고정한다.
func (sl *StreamLogger) MarkProcessExitError(err error) {
	sl.stats.Result = "error"
	if err != nil {
		sl.stats.ErrorMessage = err.Error()
	}
}

// MarkValidationError 는 프로세스 exit code는 0이지만 워크플로 필수 조건을 만족하지 못한 경우를 기록한다.
func (sl *StreamLogger) MarkValidationError(message string) {
	sl.stats.Result = "error"
	sl.stats.ErrorMessage = message
}

// MarkSuccessfulCompletion 은 별도 result 이벤트가 없는 프로바이더에서도 정상 종료 결과를 요약에 반영한다.
func (sl *StreamLogger) MarkSuccessfulCompletion() {
	if sl.stats.Result == "" {
		sl.stats.Result = "success"
	}
}

// applyUsageFromEvent 는 Codex 이벤트의 usage 필드를 stats에 반영한다.
// Codex CLI 버전별로 result/turn 이벤트 shape가 달라도 usage 키만 있으면 동일하게 처리한다.
func (sl *StreamLogger) applyUsageFromEvent(event map[string]interface{}) {
	if usage, ok := event["usage"].(map[string]interface{}); ok {
		sl.applyUsage(usage)
	}
	if result, ok := event["result"].(map[string]interface{}); ok {
		if usage, ok := result["usage"].(map[string]interface{}); ok {
			sl.applyUsage(usage)
		}
	}
}

func (sl *StreamLogger) applyUsage(usage map[string]interface{}) {
	if input, ok := usage["input_tokens"].(float64); ok {
		sl.stats.InputTokens = int(input)
	}
	if cachedInput, ok := usage["cached_input_tokens"].(float64); ok {
		sl.stats.CachedInputTokens = int(cachedInput)
	}
	if output, ok := usage["output_tokens"].(float64); ok {
		sl.stats.OutputTokens = int(output)
	}
	if reasoningOutput, ok := usage["reasoning_output_tokens"].(float64); ok {
		sl.stats.ReasoningOutputTokens = int(reasoningOutput)
	}
}

// ValidateCompletion 은 티켓 모드별 필수 MCP 워크플로가 실제로 관찰됐는지 검증한다.
// plan 모드: append_ticket 성공 확인
// review 모드: add_comment 성공 확인
// run 모드: complete_ticket 성공 확인
func (sl *StreamLogger) ValidateCompletion(mode string) error {
	requiredTool := requiredToolForMode(mode)
	if requiredTool == "" {
		return nil
	}
	successCount := sl.successfulTools[requiredTool]

	// comment-only / run 워크플로의 필수 도구는 실행당 정확히 한 번만 호출되어야 한다.
	// 같은 프로세스에서 중간 댓글과 최종 댓글을 각각 남기면 결과가 모순될 수 있으므로,
	// 두 번째 성공 호출이 관찰되면 성공으로 간주하지 않고 명시적 오류로 처리한다.
	if successCount > 1 {
		return fmt.Errorf(
			"필수 MCP 도구 '%s'가 %d회 성공했습니다. 이 모드에서는 정확히 1회만 호출해야 합니다",
			requiredTool,
			successCount,
		)
	}

	// Codex: parseCodexLine으로 처리하므로 successfulTools/failedTools 정보가 정확하다.
	// Copilot: parseCopilotLine → handleCopilotToolComplete으로 처리하므로 동일하게 검증한다.
	// 두 프로바이더 모두 tool 성공/실패가 successfulTools에 정확히 기록된다.
	if sl.providerName == provider.ProviderCodex || sl.providerName == provider.ProviderCopilot {
		if successCount == 1 {
			return nil
		}
		if failureMessage := sl.firstFailureForTool(requiredTool); failureMessage != "" {
			return fmt.Errorf("필수 MCP 도구 '%s' 호출이 실패했습니다: %s", requiredTool, failureMessage)
		}
		if len(sl.failedTools) > 0 {
			// "선행 도구 실패" 표현은 인과관계를 암시하므로 사용하지 않는다.
			// failedTools는 add_comment 미호출과 무관한 별개의 도구 실패일 수 있다.
			// 예) rg가 존재하지 않는 경로로 실패했지만, add_comment 자체는 호출되지 않은 상황.
			return fmt.Errorf(
				"필수 MCP 도구 '%s' 성공을 확인하지 못했습니다 (세션 내 실패한 도구: %s)",
				requiredTool,
				sl.failedToolSummary(),
			)
		}
		return fmt.Errorf("필수 MCP 도구 '%s' 성공을 확인하지 못했습니다", requiredTool)
	}

	if sl.attemptedTools[requiredTool] > 0 || successCount == 1 {
		return nil
	}
	// Claude result 이벤트에 오류가 있으면 (예: max_iterations 초과) 에러 메시지에 함께 포함한다.
	// 그래야 운영자가 로그 요약만 보고도 AI 측 원인을 바로 파악할 수 있다.
	if sl.stats.Result == "error" && sl.stats.ErrorMessage != "" {
		return fmt.Errorf(
			"필수 MCP 도구 '%s' 호출을 확인하지 못했습니다 (Claude 결과 오류: %s)",
			requiredTool,
			sl.stats.ErrorMessage,
		)
	}
	return fmt.Errorf("필수 MCP 도구 '%s' 호출을 확인하지 못했습니다", requiredTool)
}

// formatTokenSummary 는 사용 가능한 토큰 지표만 골라 한 줄 요약으로 조합한다.
func (sl *StreamLogger) formatTokenSummary() string {
	if sl.stats.InputTokens == 0 &&
		sl.stats.CachedInputTokens == 0 &&
		sl.stats.OutputTokens == 0 &&
		sl.stats.ReasoningOutputTokens == 0 {
		return ""
	}

	parts := []string{
		fmt.Sprintf("입력=%d", sl.stats.InputTokens),
	}
	if sl.stats.CachedInputTokens > 0 {
		parts = append(parts, fmt.Sprintf("캐시=%d", sl.stats.CachedInputTokens))
	}
	parts = append(parts, fmt.Sprintf("출력=%d", sl.stats.OutputTokens))
	if sl.stats.ReasoningOutputTokens > 0 {
		parts = append(parts, fmt.Sprintf("추론=%d", sl.stats.ReasoningOutputTokens))
	}
	parts = append(parts, fmt.Sprintf("합계=%d", sl.stats.InputTokens+sl.stats.OutputTokens))
	return strings.Join(parts, ", ")
}

// recordToolAttempt 는 provider별 이벤트 차이를 숨기고 공통 집계를 수행한다.
func (sl *StreamLogger) recordToolAttempt(toolName string) {
	if toolName == "" {
		return
	}
	sl.stats.ToolUseCount++
	sl.attemptedTools[toolName]++
}

// recordToolAttemptOnce 는 동일한 이벤트 ID가 delta/message 양쪽에 반복 출력될 때 중복 집계를 막는다.
// ID가 없는 이벤트는 provider가 dedupe 단서를 주지 않은 것이므로 기존처럼 호출 단위로 집계한다.
func (sl *StreamLogger) recordToolAttemptOnce(eventID string, toolName string) bool {
	if toolName == "" {
		return false
	}
	if eventID != "" {
		if _, exists := sl.seenToolEventIDs[eventID]; exists {
			return false
		}
		sl.seenToolEventIDs[eventID] = struct{}{}
	}
	sl.recordToolAttempt(toolName)
	return true
}

// recordToolSuccess 는 필수 도구 성공 여부 판정을 위해 별도 누적한다.
func (sl *StreamLogger) recordToolSuccess(toolName string) {
	if toolName == "" {
		return
	}
	sl.successfulTools[toolName]++
}

// recordToolFailure 는 실패한 도구와 메시지를 후처리 검증에 남긴다.
func (sl *StreamLogger) recordToolFailure(toolName string, message string) {
	if toolName == "" {
		return
	}
	sl.failedTools = append(sl.failedTools, toolFailure{
		toolName: toolName,
		message:  message,
	})
}

// firstFailureForTool 은 특정 도구의 첫 실패 메시지를 반환한다.
func (sl *StreamLogger) firstFailureForTool(toolName string) string {
	for _, failure := range sl.failedTools {
		if failure.toolName == toolName {
			return failure.message
		}
	}
	return ""
}

// failedToolSummary 는 여러 실패를 한 줄로 압축해 보고 메시지에 사용한다.
func (sl *StreamLogger) failedToolSummary() string {
	if len(sl.failedTools) == 0 {
		return ""
	}

	summaries := make([]string, 0, len(sl.failedTools))
	for _, failure := range sl.failedTools {
		summaries = append(summaries, fmt.Sprintf("%s=%s", failure.toolName, failure.message))
	}
	return strings.Join(summaries, "; ")
}

func collectTextValues(event map[string]interface{}) []string {
	texts := make([]string, 0)
	if text, ok := event["text"].(string); ok && text != "" {
		texts = append(texts, text)
	}
	if content, exists := event["content"]; exists {
		texts = append(texts, collectTextFromContent(content)...)
	}
	if message, ok := event["message"].(map[string]interface{}); ok {
		if text, ok := message["text"].(string); ok && text != "" {
			texts = append(texts, text)
		}
		if content, exists := message["content"]; exists {
			texts = append(texts, collectTextFromContent(content)...)
		}
	}
	return texts
}

func collectTextFromContent(content interface{}) []string {
	switch typed := content.(type) {
	case string:
		if typed == "" {
			return nil
		}
		return []string{typed}
	case []interface{}:
		texts := make([]string, 0, len(typed))
		for _, block := range typed {
			blockMap, ok := block.(map[string]interface{})
			if !ok {
				continue
			}
			blockType, _ := blockMap["type"].(string)
			if blockType != "" && blockType != "text" && blockType != "output_text" {
				continue
			}
			if text, ok := blockMap["text"].(string); ok && text != "" {
				texts = append(texts, text)
			}
		}
		return texts
	default:
		return nil
	}
}

func toolNameFromMap(item map[string]interface{}) string {
	if toolName := stringField(item, "tool"); toolName != "" {
		return toolName
	}
	if toolName := stringField(item, "name"); toolName != "" {
		return toolName
	}
	if function, ok := item["function"].(map[string]interface{}); ok {
		return stringField(function, "name")
	}
	return ""
}

func hasToolCallSignal(item map[string]interface{}) bool {
	if itemType := stringField(item, "type"); itemType == "tool_use" || itemType == "mcp_tool_call" || itemType == "function_call" {
		return true
	}
	for _, key := range []string{
		"input",
		"arguments",
		"args",
		"status",
		"server",
		"function",
		"call_id",
		"tool_call_id",
		"item_id",
	} {
		if _, exists := item[key]; exists {
			return true
		}
	}
	return false
}

func errorMessageFromMap(item map[string]interface{}) string {
	if message := stringField(item, "error_message"); message != "" {
		return message
	}
	if message := stringField(item, "message"); message != "" {
		return message
	}
	if message := stringField(item, "error"); message != "" {
		return message
	}
	if errorBody, ok := item["error"].(map[string]interface{}); ok {
		if message := stringField(errorBody, "message"); message != "" {
			return message
		}
	}
	return "MCP tool call failed"
}

func stringField(item map[string]interface{}, key string) string {
	value, _ := item[key].(string)
	return strings.TrimSpace(value)
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func normalizedStatus(status string) string {
	return strings.TrimSpace(strings.ToLower(status))
}

func isTerminalToolStatus(status string) bool {
	switch status {
	case "completed", "success", "failed", "cancelled", "aborted", "error":
		return true
	default:
		return false
	}
}

func formatServerPrefix(serverName string) string {
	if serverName == "" {
		return ""
	}
	return serverName + "."
}

// requiredToolForMode 는 티켓 모드별로 반드시 성공해야 하는 MCP 도구 이름을 반환한다.
func requiredToolForMode(mode string) string {
	switch model.NormalizeTicketMode(mode) {
	case model.TicketModePlan:
		return "append_ticket"
	case model.TicketModeReview:
		return "add_comment"
	case model.TicketModeRun:
		return "complete_ticket"
	default:
		return ""
	}
}

// normalizeToolName 은 provider별 표기 차이를 제거해 동일 도구를 같은 키로 집계한다.
func normalizeToolName(toolName string) string {
	normalized := strings.TrimSpace(strings.ToLower(toolName))

	switch {
	case normalized == "add_comment",
		strings.HasSuffix(normalized, "__add_comment"),
		strings.HasSuffix(normalized, ".add_comment"),
		// Copilot MCP 도구는 works-ticket-add_comment처럼 하이픈 prefix로도 기록될 수 있다.
		strings.HasSuffix(normalized, "-add_comment"):
		return "add_comment"
	case normalized == "append_ticket",
		strings.HasSuffix(normalized, "__append_ticket"),
		strings.HasSuffix(normalized, ".append_ticket"),
		// Copilot MCP 도구는 works-ticket-append_ticket처럼 하이픈 prefix로도 기록될 수 있다.
		strings.HasSuffix(normalized, "-append_ticket"):
		return "append_ticket"
	case normalized == "complete_ticket",
		strings.HasSuffix(normalized, "__complete_ticket"),
		strings.HasSuffix(normalized, ".complete_ticket"),
		// review와 같은 comment-only 모드와 동일하게 run 모드도 works-ticket-complete_ticket 형식을 허용한다.
		strings.HasSuffix(normalized, "-complete_ticket"):
		return "complete_ticket"
	default:
		return normalized
	}
}

// resultEmoji 는 결과 상태에 맞는 이모지를 반환한다 (콘솔 가독성용).
func (sl *StreamLogger) resultEmoji() string {
	switch sl.stats.Result {
	case "success":
		return "✅ 성공"
	case "error":
		return "❌ 실패"
	default:
		if sl.stats.Result == "" {
			return "⚠️ 알 수 없음 (result 이벤트 미수신)"
		}
		return fmt.Sprintf("⚠️ %s", sl.stats.Result)
	}
}

// summarizeMapKeys 는 맵의 키 목록을 문자열로 요약한다 (로그용).
// 키가 5개를 초과하면 앞의 5개만 표시하고 나머지는 개수로 표시한다.
func summarizeMapKeys(m map[string]interface{}) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	if len(keys) > 5 {
		return fmt.Sprintf("{%s, ... +%d}", strings.Join(keys[:5], ", "), len(keys)-5)
	}
	return fmt.Sprintf("{%s}", strings.Join(keys, ", "))
}
