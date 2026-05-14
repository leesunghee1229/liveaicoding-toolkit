package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync"
	"testing"
	"time"

	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/testutil"
)

type unusedTestProvider struct{}

func (p *unusedTestProvider) Name() string {
	return "unused-test-provider"
}

func (p *unusedTestProvider) BuildCommand(string, string, string, string, string, string) *exec.Cmd {
	return exec.Command("__ai_toolkit_test_mode_should_not_execute__")
}

func (p *unusedTestProvider) SupportsStreamParsing() bool {
	return false
}

func TestRunTicketTestModeCompletesRunPlanReviewAndCleansLocalState(t *testing.T) {
	testCases := []struct {
		name         string
		mode         string
		pickupPath   string
		mcpTool      string
		completePath string
		processKey   string
	}{
		{
			name:         "run",
			mode:         model.TicketModeRun,
			pickupPath:   "/agent/pickup-ticket",
			mcpTool:      "complete_ticket",
			completePath: "/agent/release-run-ticket-lock",
			processKey:   "ticket:LIVEAI_PREOPEN1_116",
		},
		{
			name:         "plan",
			mode:         model.TicketModePlan,
			pickupPath:   "/agent/pickup-plan-ticket",
			mcpTool:      "append_ticket",
			completePath: "/agent/complete-plan-ticket",
			processKey:   "plan:LIVEAI_PREOPEN1_116",
		},
		{
			name:         "review",
			mode:         model.TicketModeReview,
			pickupPath:   "/agent/pickup-code-review-ticket",
			mcpTool:      "add_comment",
			completePath: "/agent/complete-code-review-ticket",
			processKey:   "review:LIVEAI_PREOPEN1_116",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			sequence := make([]string, 0, 3)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case tc.pickupPath:
					mu.Lock()
					sequence = append(sequence, "pickup")
					mu.Unlock()
					_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
				case "/mcp":
					var req struct {
						Method string `json:"method"`
						Params struct {
							Name      string            `json:"name"`
							Arguments map[string]string `json:"arguments"`
						} `json:"params"`
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Fatalf("decode MCP request: %v", err)
					}
					if req.Method != "tools/call" {
						t.Fatalf("MCP method = %s, want tools/call", req.Method)
					}
					if req.Params.Name != tc.mcpTool {
						t.Fatalf("MCP tool = %s, want %s", req.Params.Name, tc.mcpTool)
					}
					if req.Params.Arguments["ticketKey"] != "LIVEAI_PREOPEN1_116" {
						t.Fatalf("ticketKey argument = %s", req.Params.Arguments["ticketKey"])
					}
					if req.Params.Arguments["body"] != "테스트 동작 완료" {
						t.Fatalf("body argument = %s", req.Params.Arguments["body"])
					}
					mu.Lock()
					sequence = append(sequence, "mcp")
					mu.Unlock()
					_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`))
				case tc.completePath:
					mu.Lock()
					sequence = append(sequence, "complete")
					mu.Unlock()
					_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
				default:
					t.Errorf("unexpected path: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			appConfig := testutil.Config(server.URL)
			appConfig.MCPURL = server.URL + "/mcp?x-user-key=secret-query"
			pm := NewProcessManagerWithOptions(t.TempDir(), 1, appConfig, &unusedTestProvider{}, TestModeOptions{
				Enabled:         true,
				CompletionDelay: time.Millisecond,
			})

			if err := pm.RunTicket(context.Background(), model.RunningTicket{
				TicketKey:  "LIVEAI_PREOPEN1_116",
				Mode:       tc.mode,
				Identifier: "ai-toolkit-test",
			}); err != nil {
				t.Fatalf("RunTicket returned error: %v", err)
			}
			waitProcessManager(t, pm)

			mu.Lock()
			gotSequence := append([]string(nil), sequence...)
			mu.Unlock()
			wantSequence := []string{"pickup", "mcp", "complete"}
			if len(gotSequence) != len(wantSequence) {
				t.Fatalf("sequence = %v, want %v", gotSequence, wantSequence)
			}
			for i := range wantSequence {
				if gotSequence[i] != wantSequence[i] {
					t.Fatalf("sequence = %v, want %v", gotSequence, wantSequence)
				}
			}
			if pm.RunningCount() != 0 {
				t.Fatalf("RunningCount = %d, want 0", pm.RunningCount())
			}
			if pm.IsRunning(tc.processKey) {
				t.Fatalf("process key %s is still running", tc.processKey)
			}
			if len(pm.semaphore) != 0 || len(pm.planSemaphore) != 0 {
				t.Fatalf("semaphores were not released: run=%d plan=%d", len(pm.semaphore), len(pm.planSemaphore))
			}
			if len(pm.runningIdentifiers) != 0 {
				t.Fatalf("running identifiers were not cleared: %v", pm.runningIdentifiers)
			}
		})
	}
}

func waitProcessManager(t *testing.T, pm *ProcessManager) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		pm.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for test mode completion")
	}
}
