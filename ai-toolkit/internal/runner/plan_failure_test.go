package runner

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/testutil"
)

type failingPlanProvider struct{}

func (p *failingPlanProvider) Name() string {
	return "failing-test"
}

func (p *failingPlanProvider) BuildCommand(string, string, string, string, string, string) *exec.Cmd {
	return exec.Command("sh", "-c", "exit 1")
}

func (p *failingPlanProvider) SupportsStreamParsing() bool {
	return false
}

type startFailReviewProvider struct{}

func (p *startFailReviewProvider) Name() string {
	return "start-fail-review-test"
}

func (p *startFailReviewProvider) BuildCommand(string, string, string, string, string, string) *exec.Cmd {
	return exec.Command("/__ai_toolkit_missing_review_binary__")
}

func (p *startFailReviewProvider) SupportsStreamParsing() bool {
	return false
}

func TestRunTicketCleansUpPlanStateWhenProcessFails(t *testing.T) {
	var completeCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/pickup-plan-ticket":
			_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
		case "/agent/complete-plan-ticket":
			completeCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		case "/agent/report-run-event":
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pm := NewProcessManager(t.TempDir(), 1, testutil.Config(server.URL), &failingPlanProvider{})
	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey:  "WORKS_AUTH_1",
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
		t.Fatal("timed out waiting for failed plan process cleanup")
	}

	if got := completeCalls.Load(); got != 1 {
		t.Fatalf("expected complete-plan cleanup to be called once, got %d", got)
	}
}

// retryCompleteTicketSucceedsOnThirdAttempt 는 ValidateCompletion 실패 후
// MCP complete_ticket 3번째 시도에서 성공하는 경우 nil을 반환하는지 확인한다.
// lazy retry 메커니즘의 핵심 복구 경로다.
func TestRetryCompleteTicketSucceedsOnThirdAttempt(t *testing.T) {
	var callCount atomic.Int32

	// MCP 서버 모킹: 처음 2회는 500 에러, 3번째부터 성공
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callCount.Add(1)
		if n < 3 {
			// 첫 2회 실패
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"server error"}`))
			return
		}
		// 3번째부터 성공
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	defer mcpServer.Close()

	// testutil.Config에 MCPURL 설정
	cfg := testutil.Config("http://unused-api")
	cfg.MCPURL = mcpServer.URL

	pm := NewProcessManager(t.TempDir(), 1, cfg, &failingPlanProvider{})

	ticket := model.RunningTicket{
		TicketKey:  "RETRY_TEST_1",
		Mode:       model.TicketModeRun,
		Identifier: "ai-agent",
	}
	originalErr := fmt.Errorf("필수 MCP 도구 'complete_ticket' 호출을 확인하지 못했습니다")

	// retryCompleteTicket 은 run 모드 전용 복구 메서드다.
	// 딜레이를 최소화하기 위해 단위 테스트에서는 직접 호출한다.
	// 첫 두 번은 실패하고 세 번째에서 성공하므로 nil이 반환되어야 한다.
	//
	// 실제 딜레이(5s+10s+...)가 걸리면 테스트가 너무 느려지므로
	// 이 테스트는 복구 성공 여부만 검증하고 딜레이는 별도로 확인하지 않는다.
	// (딜레이 로직은 코드 리뷰로 검증)
	result := pm.retryCompleteTicket(ticket, "최종 보고서 내용", originalErr)
	if result != nil {
		t.Fatalf("expected retryCompleteTicket to return nil on success, got: %v", result)
	}

	// 3번 호출되어야 함 (2회 실패 + 1회 성공)
	if got := callCount.Load(); got != 3 {
		t.Fatalf("expected 3 MCP calls (2 failures + 1 success), got %d", got)
	}
}

// TestRetryCompleteTicketReturnsOriginalErrAfterAllAttempts 는 모든 재시도가 실패했을 때
// 원래 validationErr를 그대로 반환하는지 확인한다.
func TestRetryCompleteTicketReturnsOriginalErrAfterAllAttempts(t *testing.T) {
	// MCP 서버: 항상 실패
	mcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"always failing"}`))
	}))
	defer mcpServer.Close()

	cfg := testutil.Config("http://unused-api")
	cfg.MCPURL = mcpServer.URL

	pm := NewProcessManager(t.TempDir(), 1, cfg, &failingPlanProvider{})

	ticket := model.RunningTicket{
		TicketKey:  "RETRY_TEST_2",
		Mode:       model.TicketModeRun,
		Identifier: "ai-agent",
	}
	originalErr := fmt.Errorf("필수 MCP 도구 'complete_ticket' 호출을 확인하지 못했습니다")

	result := pm.retryCompleteTicket(ticket, "", originalErr)
	// 5회 모두 실패하면 originalErr가 그대로 반환되어야 한다
	if result == nil {
		t.Fatal("expected retryCompleteTicket to return originalErr when all retries fail, got nil")
	}
	if result.Error() != originalErr.Error() {
		t.Fatalf("expected original error %q, got %q", originalErr.Error(), result.Error())
	}
}

func TestRunTicketCleansUpReviewStateWhenProcessStartFails(t *testing.T) {
	var completeCalls atomic.Int32
	var reportCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/pickup-code-review-ticket":
			_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
		case "/agent/complete-code-review-ticket":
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

	pm := NewProcessManager(t.TempDir(), 1, testutil.Config(server.URL), &startFailReviewProvider{})
	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey:  "WORKS_AUTH_1",
		Mode:       model.TicketModeReview,
		Identifier: "ai-reviewer",
	}); err == nil {
		t.Fatal("expected RunTicket to return start failure error")
	}

	if got := completeCalls.Load(); got != 1 {
		t.Fatalf("expected complete-code-review cleanup to be called once, got %d", got)
	}

	deadline := time.After(2 * time.Second)
	for reportCalls.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for start failure report")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}
