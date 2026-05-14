package runner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/provider"
	"ai-mvp/ai-toolkit/internal/testutil"
)

type codexJSONProvider struct {
	lines       []string
	stderrLines []string
}

func (p *codexJSONProvider) Name() string {
	return provider.ProviderCodex
}

func (p *codexJSONProvider) BuildCommand(string, string, string, string, string, string) *exec.Cmd {
	commands := make([]string, 0, 2)
	if len(p.lines) > 0 {
		commands = append(commands, "printf '%s\\n' "+strings.Join(quoteShellArgs(p.lines), " "))
	}
	if len(p.stderrLines) > 0 {
		// 실제 CLI가 JSONL 이벤트를 stderr로 내보내는 경우를 재현한다.
		commands = append(commands, "printf '%s\\n' "+strings.Join(quoteShellArgs(p.stderrLines), " ")+" >&2")
	}

	return exec.Command("sh", "-c", strings.Join(commands, "; "))
}

func (p *codexJSONProvider) SupportsStreamParsing() bool {
	return false
}

func quoteShellArgs(lines []string) []string {
	quotedLines := make([]string, 0, len(lines))
	for _, line := range lines {
		// JSONL 샘플은 작은 고정 문자열만 사용하므로 single quote escaping만 추가해도 충분하다.
		quotedLines = append(quotedLines, "'"+strings.ReplaceAll(line, "'", "'\\''")+"'")
	}
	return quotedLines
}

func TestRunTicketTreatsMissingPlanCommentAsFailure(t *testing.T) {
	var completeCalls atomic.Int32
	var reportCalls atomic.Int32
	var reportBody string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/pickup-plan-ticket":
			_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
		case "/agent/complete-plan-ticket":
			completeCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		case "/agent/report-run-event":
			reportCalls.Add(1)
			bodyBytes, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("failed to read report body: %v", err)
			}
			reportBody = string(bodyBytes)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pm := NewProcessManager(t.TempDir(), 1, testutil.Config(server.URL), &codexJSONProvider{
		lines: []string{
			`{"type":"thread.started","thread_id":"thread-missing-comment"}`,
			`{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"works-ticket","tool":"get_ticket_detail","status":"failed","error":{"message":"user cancelled MCP tool call"}}}`,
			`{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"티켓 본문을 읽지 못해 계획을 작성하지 않았습니다."}}`,
			`{"type":"turn.completed","usage":{"input_tokens":42,"output_tokens":12}}`,
		},
	})

	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey:  "LIVEAI_PREOPEN1_92",
		Mode:       model.TicketModePlan,
		Identifier: "ai-planner",
	}); err != nil {
		t.Fatalf("RunTicket returned error: %v", err)
	}

	done := make(chan struct{})
	go func() {
		pm.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for plan validation failure cleanup")
	}

	if got := completeCalls.Load(); got != 1 {
		t.Fatalf("expected one cleanup complete-plan call, got %d", got)
	}
	if got := reportCalls.Load(); got != 1 {
		t.Fatalf("expected one error report for missing append_ticket, got %d", got)
	}
	if !strings.Contains(reportBody, "append_ticket") {
		t.Fatalf("expected report body to mention missing append_ticket, got: %s", reportBody)
	}
}

func TestRunTicketDoesNotReportErrorWhenPlanCommentSucceeds(t *testing.T) {
	var completeCalls atomic.Int32
	var reportCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/pickup-plan-ticket":
			_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
		case "/agent/complete-plan-ticket":
			completeCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		case "/agent/report-run-event":
			reportCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pm := NewProcessManager(t.TempDir(), 1, testutil.Config(server.URL), &codexJSONProvider{
		lines: []string{
			`{"type":"thread.started","thread_id":"thread-plan-success"}`,
			`{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"works-ticket","tool":"append_ticket","status":"completed"}}`,
			`{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"계획을 본문에 추가했습니다."}}`,
			`{"type":"turn.completed","usage":{"input_tokens":55,"output_tokens":13}}`,
		},
	})

	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey:  "LIVEAI_PREOPEN1_92",
		Mode:       model.TicketModePlan,
		Identifier: "ai-planner",
	}); err != nil {
		t.Fatalf("RunTicket returned error: %v", err)
	}

	done := make(chan struct{})
	go func() {
		pm.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for successful plan process")
	}

	if got := completeCalls.Load(); got != 1 {
		t.Fatalf("expected one successful complete-plan call, got %d", got)
	}
	if got := reportCalls.Load(); got != 0 {
		t.Fatalf("expected no error reports for successful append_ticket, got %d", got)
	}
}

func TestRunTicketAcceptsCodexAssistantMessagePlanComment(t *testing.T) {
	var completeCalls atomic.Int32
	var reportCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/pickup-plan-ticket":
			_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
		case "/agent/complete-plan-ticket":
			completeCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		case "/agent/report-run-event":
			reportCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pm := NewProcessManager(t.TempDir(), 1, testutil.Config(server.URL), &codexJSONProvider{
		lines: []string{
			`{"type":"assistant.message_delta","message":{"content":[{"type":"text","text":"계획을 본문에 추가하겠습니다."}]}}`,
			`{"type":"assistant.message","message":{"content":[{"type":"tool_use","id":"call_append_ticket","name":"mcp__works_ticket__append_ticket","input":{"ticketKey":"LIVEAI_PREOPEN1_92","body":"계획"}}]}}`,
			`{"type":"assistant.turn_end"}`,
			`{"type":"result","subtype":"success"}`,
		},
	})

	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey:  "LIVEAI_PREOPEN1_92",
		Mode:       model.TicketModePlan,
		Identifier: "ai-planner",
	}); err != nil {
		t.Fatalf("RunTicket returned error: %v", err)
	}

	done := make(chan struct{})
	go func() {
		pm.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for assistant.message plan process")
	}

	if got := completeCalls.Load(); got != 1 {
		t.Fatalf("expected one successful complete-plan call, got %d", got)
	}
	if got := reportCalls.Load(); got != 0 {
		t.Fatalf("expected no error reports for assistant.message append_ticket, got %d", got)
	}
}

func TestRunTicketAcceptsRunCompletionFromStderrJSONL(t *testing.T) {
	var releaseCalls atomic.Int32
	var reportCalls atomic.Int32

	// RUN 모드의 정상 완료 흐름만 모킹한다.
	// stderr JSONL에서 complete_ticket 성공을 감지하면 오류 보고 없이 실행 락 해제 API만 호출되어야 한다.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/pickup-ticket":
			_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
		case "/agent/release-run-ticket-lock":
			releaseCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		case "/agent/report-run-event":
			reportCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// stdout에는 일반 assistant 메시지만 출력하고, 필수 MCP 도구 성공 이벤트는 stderr에만 출력한다.
	// 기존 stdout 전용 파싱 구조에서는 이 complete_ticket 성공을 놓쳐 후처리 검증이 실패하던 케이스를 재현한다.
	pm := NewProcessManager(t.TempDir(), 1, testutil.Config(server.URL), &codexJSONProvider{
		lines: []string{
			`{"type":"assistant.message","message":{"content":[{"type":"text","text":"작업을 완료했습니다."}]}}`,
		},
		stderrLines: []string{
			// Copilot/Codex 계열 CLI가 MCP 성공 이벤트를 stderr로 출력해도 후처리 검증이 통과해야 한다.
			`{"type":"item.completed","item":{"id":"item_complete","type":"mcp_tool_call","server":"works-ticket","tool":"complete_ticket","status":"completed"}}`,
			`{"type":"result","subtype":"success"}`,
		},
	})

	// RUN 티켓을 실제 ProcessManager 경로로 실행해 pickup, 스트림 파싱, 후처리 검증, 락 해제까지 확인한다.
	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey:  "LIVEAI_PREOPEN1_123",
		Mode:       model.TicketModeRun,
		Identifier: "ai-runner",
	}); err != nil {
		t.Fatalf("RunTicket returned error: %v", err)
	}

	// RunTicket은 프로세스를 goroutine에서 마무리하므로 WaitGroup 종료까지 기다린 뒤 API 호출 결과를 검증한다.
	done := make(chan struct{})
	go func() {
		pm.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stderr JSONL run process")
	}

	// complete_ticket 성공을 stderr에서 정상 감지했다면 RUN 모드 후처리로 실행 락이 정확히 한 번 해제된다.
	if got := releaseCalls.Load(); got != 1 {
		t.Fatalf("expected one run lock release call, got %d", got)
	}
	// stderr 이벤트를 놓치면 report-run-event(error)가 호출되므로, 0회 호출을 확인해 회귀를 방지한다.
	if got := reportCalls.Load(); got != 0 {
		t.Fatalf("expected no error reports for stderr complete_ticket, got %d", got)
	}
}
