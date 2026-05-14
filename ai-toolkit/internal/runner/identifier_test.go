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

type sleepingRunProvider struct{}

func (p *sleepingRunProvider) Name() string {
	return "sleeping-test"
}

func (p *sleepingRunProvider) BuildCommand(string, string, string, string, string, string) *exec.Cmd {
	return exec.Command(
		"sh",
		"-c",
		`printf '%s\n' '{"name":"complete_ticket","input":{"ticketKey":"WORKS_AUTH_1"}}'; sleep 0.2`,
	)
}

func (p *sleepingRunProvider) SupportsStreamParsing() bool {
	return false
}

func TestRunTicketRejectsMissingServerIdentifier(t *testing.T) {
	var pickupCalls atomic.Int32
	var reportCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/pickup-ticket":
			pickupCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
		case "/agent/report-run-event":
			reportCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pm := NewProcessManager(t.TempDir(), 1, testutil.Config(server.URL), &sleepingRunProvider{})
	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey: "WORKS_AUTH_1",
		Mode:      model.TicketModeRun,
	}); err != nil {
		t.Fatalf("RunTicket returned error: %v", err)
	}

	if got := pickupCalls.Load(); got != 0 {
		t.Fatalf("expected no pickup calls for missing identifier, got %d", got)
	}
	if got := reportCalls.Load(); got != 1 {
		t.Fatalf("expected one error report for missing identifier, got %d", got)
	}
}

func TestRunTicketPreventsLocalDuplicateIdentifier(t *testing.T) {
	var pickupCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/agent/pickup-ticket":
			pickupCalls.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true}}`))
		case "/agent/release-run-ticket-lock":
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true}}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	pm := NewProcessManager(t.TempDir(), 2, testutil.Config(server.URL), &sleepingRunProvider{})
	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey:  "WORKS_AUTH_1",
		Mode:       model.TicketModeRun,
		Identifier: "ai-worker-1",
	}); err != nil {
		t.Fatalf("first RunTicket returned error: %v", err)
	}

	if err := pm.RunTicket(context.Background(), model.RunningTicket{
		TicketKey:  "WORKS_AUTH_2",
		Mode:       model.TicketModeRun,
		Identifier: "ai-worker-1",
	}); err != nil {
		t.Fatalf("second RunTicket returned error: %v", err)
	}

	done := make(chan struct{})
	go func() {
		pm.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for run process cleanup")
	}

	if got := pickupCalls.Load(); got != 1 {
		t.Fatalf("expected only one pickup call for duplicate identifier, got %d", got)
	}
}
