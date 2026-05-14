package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/testutil"
)

func TestPickupTicketParsesClaimedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/pickup-ticket" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	result, err := PickupTicket(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1")
	if err != nil {
		t.Fatalf("PickupTicket returned error: %v", err)
	}
	if !result.Claimed {
		t.Fatal("expected claimed=true")
	}
}

func TestPickupTicketParsesFalseClaimedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":false},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	result, err := PickupTicket(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1")
	if err != nil {
		t.Fatalf("PickupTicket returned error: %v", err)
	}
	if result.Claimed {
		t.Fatal("expected claimed=false")
	}
}

func TestPickupTicketParsesReasonResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":false,"reason":"identifier-busy"},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	result, err := PickupTicket(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1")
	if err != nil {
		t.Fatalf("PickupTicket returned error: %v", err)
	}
	if result.Claimed {
		t.Fatal("expected claimed=false")
	}
	if result.Reason != model.PickupReasonIdentifierBusy {
		t.Fatalf("expected identifier-busy reason, got: %s", result.Reason)
	}
}

func TestPickupTicketRejectsMissingClaimedField(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"success":true,"data":{"claimed":true}},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	_, err := PickupTicket(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1")
	if err == nil {
		t.Fatal("expected missing claimed field error")
	}
	if !strings.Contains(err.Error(), "data.claimed") {
		t.Fatalf("expected data.claimed error, got: %v", err)
	}
}

func TestFetchPlanningTicketsSetsPlanMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/planning-tickets" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":[{"ticketKey":"WORKS_AUTH_1","identifier":"ai-worker-1","aiModel":"gpt-5.4","aiEffort":"high"}],"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	tickets, err := FetchPlanningTickets(context.Background(), testutil.Config(server.URL))
	if err != nil {
		t.Fatalf("FetchPlanningTickets returned error: %v", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("expected 1 ticket, got %d", len(tickets))
	}
	if tickets[0].Mode != model.TicketModePlan {
		t.Fatalf("expected plan mode, got %q", tickets[0].Mode)
	}
	if tickets[0].Identifier != "ai-worker-1" {
		t.Fatalf("expected identifier to be preserved, got %q", tickets[0].Identifier)
	}
}

func TestFetchRunningTicketsFiltersByProjectKey(t *testing.T) {
	// RUN 폴링은 로컬 projectKey와 일치하는 티켓만 프로세스 실행 후보로 넘겨야 한다.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/running-tickets" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":[{"ticketKey":"WORKS_AUTH_1","identifier":"ai-worker-1"},{"ticketKey":"LIVEAI_PREOPEN1_144","identifier":"ai-worker-2"}],"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	appConfig := testutil.Config(server.URL)
	appConfig.ProjectKey = "WORKS_AUTH"

	tickets, err := FetchRunningTickets(context.Background(), appConfig)
	if err != nil {
		t.Fatalf("FetchRunningTickets returned error: %v", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("expected 1 filtered ticket, got %d", len(tickets))
	}
	if tickets[0].TicketKey != "WORKS_AUTH_1" {
		t.Fatalf("expected WORKS_AUTH_1, got %s", tickets[0].TicketKey)
	}
}

func TestFetchPlanningAndReviewTicketsFilterByProjectKey(t *testing.T) {
	// PLAN/REVIEW 폴링도 RUN과 동일한 projectKey prefix 정책을 사용해야 한다.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":[{"ticketKey":"WORKS_AUTH_1","identifier":"ai-worker-1"},{"ticketKey":"WORKS_1","identifier":"ai-worker-2"}],"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	appConfig := testutil.Config(server.URL)
	appConfig.ProjectKey = "WORKS_AUTH"

	planningTickets, err := FetchPlanningTickets(context.Background(), appConfig)
	if err != nil {
		t.Fatalf("FetchPlanningTickets returned error: %v", err)
	}
	if len(planningTickets) != 1 || planningTickets[0].TicketKey != "WORKS_AUTH_1" {
		t.Fatalf("unexpected planning tickets: %+v", planningTickets)
	}

	reviewTickets, err := FetchCodeReviewTickets(context.Background(), appConfig)
	if err != nil {
		t.Fatalf("FetchCodeReviewTickets returned error: %v", err)
	}
	if len(reviewTickets) != 1 || reviewTickets[0].TicketKey != "WORKS_AUTH_1" {
		t.Fatalf("unexpected review tickets: %+v", reviewTickets)
	}
}

func TestPickupTicketSkipsHTTPWhenProjectKeyMismatches(t *testing.T) {
	// mismatch 티켓은 선점 API를 호출하면 안 된다. 호출 전에 로컬에서 차단한다.
	var called atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	appConfig := testutil.Config(server.URL)
	appConfig.ProjectKey = "WORKS_AUTH"

	result, err := PickupTicket(context.Background(), appConfig, "LIVEAI_PREOPEN1_144")
	if err != nil {
		t.Fatalf("PickupTicket returned error: %v", err)
	}
	if result.Claimed {
		t.Fatal("expected mismatched ticket not to be claimed")
	}
	if result.Reason != model.PickupReasonProjectMismatch {
		t.Fatalf("expected project mismatch reason, got %s", result.Reason)
	}
	if called.Load() {
		t.Fatal("expected pickup API not to be called for mismatched projectKey")
	}
}

func TestFetchCodeReviewTicketsSetsReviewMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/code-review-tickets" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":[{"ticketKey":"WORKS_AUTH_1","identifier":"ai-reviewer","aiModel":"gpt-5.4","aiEffort":"high"}],"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	tickets, err := FetchCodeReviewTickets(context.Background(), testutil.Config(server.URL))
	if err != nil {
		t.Fatalf("FetchCodeReviewTickets returned error: %v", err)
	}
	if len(tickets) != 1 {
		t.Fatalf("expected 1 ticket, got %d", len(tickets))
	}
	if tickets[0].Mode != model.TicketModeReview {
		t.Fatalf("expected review mode, got %q", tickets[0].Mode)
	}
	if tickets[0].Identifier != "ai-reviewer" {
		t.Fatalf("expected identifier to be preserved, got %q", tickets[0].Identifier)
	}
}

func TestPickupPlanTicketUsesPlanEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/pickup-plan-ticket" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	result, err := PickupPlanTicket(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1")
	if err != nil {
		t.Fatalf("PickupPlanTicket returned error: %v", err)
	}
	if !result.Claimed {
		t.Fatal("expected claimed=true")
	}
}

func TestPickupCodeReviewTicketUsesReviewEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/pickup-code-review-ticket" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"claimed":true},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	result, err := PickupCodeReviewTicket(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1")
	if err != nil {
		t.Fatalf("PickupCodeReviewTicket returned error: %v", err)
	}
	if !result.Claimed {
		t.Fatal("expected claimed=true")
	}
}

func TestCompletePlanTicketReportsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/complete-plan-ticket" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	if err := CompletePlanTicket(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1"); err != nil {
		t.Fatalf("CompletePlanTicket returned error: %v", err)
	}
}

func TestCompleteCodeReviewTicketReportsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/complete-code-review-ticket" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	if err := CompleteCodeReviewTicket(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1"); err != nil {
		t.Fatalf("CompleteCodeReviewTicket returned error: %v", err)
	}
}

func TestReleaseRunTicketLockReportsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/release-run-ticket-lock" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	if err := ReleaseRunTicketLock(context.Background(), testutil.Config(server.URL), "WORKS_AUTH_1"); err != nil {
		t.Fatalf("ReleaseRunTicketLock returned error: %v", err)
	}
}

func TestReportRunEventIncludesTicketMode(t *testing.T) {
	var requestBody string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/report-run-event" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}

		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("failed to read request body: %v", err)
		}
		requestBody = string(bodyBytes)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true},"timestamp":"2026-04-25T00:00:00.000Z"}`))
	}))
	defer server.Close()

	ReportRunEvent(
		context.Background(),
		testutil.Config(server.URL),
		"WORKS_AUTH_1",
		model.TicketModePlan,
		"skip",
		"identifier mismatch",
	)

	if !strings.Contains(requestBody, `"ticketMode":"plan"`) {
		t.Fatalf("expected ticketMode in request body, got: %s", requestBody)
	}
}
