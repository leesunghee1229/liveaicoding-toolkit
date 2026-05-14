package runner

import (
	"context"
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
