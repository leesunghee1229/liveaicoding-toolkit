package wsclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/testutil"

	"github.com/gorilla/websocket"
)

func TestWSClientExtendsReadDeadlineOnServerPing(t *testing.T) {
	originalDeadline := wsReadDeadline
	wsReadDeadline = 80 * time.Millisecond
	t.Cleanup(func() {
		wsReadDeadline = originalDeadline
	})

	const ticketKey = "WORKS_AUTH_1"
	upgrader := websocket.Upgrader{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent-ws" {
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade failed: %v", err)
			return
		}
		defer conn.Close()

		time.Sleep(40 * time.Millisecond)
		if err := conn.WriteControl(
			websocket.PingMessage,
			[]byte("heartbeat"),
			time.Now().Add(time.Second),
		); err != nil {
			t.Errorf("ping write failed: %v", err)
			return
		}

		time.Sleep(60 * time.Millisecond)
		if err := conn.WriteMessage(
			websocket.TextMessage,
			[]byte(`{"event":"ticket_ready","ticketKey":"`+ticketKey+`","timestamp":"2026-04-26T00:00:00.000Z"}`),
		); err != nil {
			t.Errorf("ticket write failed: %v", err)
			return
		}

		closeMessage := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done")
		if err := conn.WriteControl(websocket.CloseMessage, closeMessage, time.Now().Add(time.Second)); err != nil {
			t.Errorf("close write failed: %v", err)
		}
	}))
	defer server.Close()

	client := NewWSClient(testutil.Config(server.URL))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- client.connectAndListen(ctx)
	}()

	select {
	case ticket := <-client.TicketCh():
		if ticket.TicketKey != ticketKey {
			t.Fatalf("unexpected ticket key: %s", ticket.TicketKey)
		}
	case err := <-errCh:
		t.Fatalf("connectAndListen returned before ticket: %v", err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for ticket after server ping")
	}

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("connectAndListen returned error: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for websocket close")
	}
}

func TestWSClientMapsPlanEventToPlanMode(t *testing.T) {
	const ticketKey = "WORKS_AUTH_2"
	upgrader := websocket.Upgrader{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/agent/report-run-event" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"ok":true},"timestamp":"2026-04-26T00:00:00.000Z"}`))
			return
		}

		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade failed: %v", err)
			return
		}
		defer conn.Close()

		if err := conn.WriteMessage(
			websocket.TextMessage,
			[]byte(`{"event":"ticket_plan_requested","ticketKey":"`+ticketKey+`","identifier":"ai-worker-1","timestamp":"2026-04-26T00:00:00.000Z"}`),
		); err != nil {
			t.Errorf("plan ticket write failed: %v", err)
			return
		}

		closeMessage := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done")
		if err := conn.WriteControl(websocket.CloseMessage, closeMessage, time.Now().Add(time.Second)); err != nil {
			t.Errorf("close write failed: %v", err)
		}
	}))
	defer server.Close()

	client := NewWSClient(testutil.Config(server.URL))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- client.connectAndListen(ctx)
	}()

	select {
	case ticket := <-client.TicketCh():
		if ticket.TicketKey != ticketKey {
			t.Fatalf("unexpected ticket key: %s", ticket.TicketKey)
		}
		if ticket.Mode != model.TicketModePlan {
			t.Fatalf("expected plan mode, got %q", ticket.Mode)
		}
		if ticket.Identifier != "ai-worker-1" {
			t.Fatalf("expected identifier to be propagated, got %q", ticket.Identifier)
		}
	case err := <-errCh:
		t.Fatalf("connectAndListen returned before ticket: %v", err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for plan ticket")
	}
}

func TestWSClientMapsCodeReviewEventToReviewMode(t *testing.T) {
	const ticketKey = "WORKS_AUTH_4"
	upgrader := websocket.Upgrader{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade failed: %v", err)
			return
		}
		defer conn.Close()

		if err := conn.WriteMessage(
			websocket.TextMessage,
			[]byte(`{"event":"ticket_code_review_requested","ticketKey":"`+ticketKey+`","identifier":"ai-reviewer","timestamp":"2026-04-26T00:00:00.000Z"}`),
		); err != nil {
			t.Errorf("code review ticket write failed: %v", err)
			return
		}

		closeMessage := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done")
		if err := conn.WriteControl(websocket.CloseMessage, closeMessage, time.Now().Add(time.Second)); err != nil {
			t.Errorf("close write failed: %v", err)
		}
	}))
	defer server.Close()

	client := NewWSClient(testutil.Config(server.URL))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- client.connectAndListen(ctx)
	}()

	select {
	case ticket := <-client.TicketCh():
		if ticket.TicketKey != ticketKey {
			t.Fatalf("unexpected ticket key: %s", ticket.TicketKey)
		}
		if ticket.Mode != model.TicketModeReview {
			t.Fatalf("expected review mode, got %q", ticket.Mode)
		}
		if ticket.Identifier != "ai-reviewer" {
			t.Fatalf("expected identifier to be propagated, got %q", ticket.Identifier)
		}
	case err := <-errCh:
		t.Fatalf("connectAndListen returned before ticket: %v", err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for code review ticket")
	}
}

func TestWSClientDeliversPlanEventWithoutLocalIdentifierConfig(t *testing.T) {
	const ticketKey = "WORKS_AUTH_3"
	upgrader := websocket.Upgrader{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade failed: %v", err)
			return
		}
		defer conn.Close()

		if err := conn.WriteMessage(
			websocket.TextMessage,
			[]byte(`{"event":"ticket_plan_requested","ticketKey":"`+ticketKey+`","identifier":"other-worker","timestamp":"2026-04-26T00:00:00.000Z"}`),
		); err != nil {
			t.Errorf("plan ticket write failed: %v", err)
			return
		}

		closeMessage := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done")
		if err := conn.WriteControl(websocket.CloseMessage, closeMessage, time.Now().Add(time.Second)); err != nil {
			t.Errorf("close write failed: %v", err)
		}
	}))
	defer server.Close()

	client := NewWSClient(testutil.Config(server.URL))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- client.connectAndListen(ctx)
	}()

	select {
	case ticket := <-client.TicketCh():
		if ticket.TicketKey != ticketKey {
			t.Fatalf("unexpected ticket key: %s", ticket.TicketKey)
		}
		if ticket.Mode != model.TicketModePlan {
			t.Fatalf("expected plan mode, got %q", ticket.Mode)
		}
		if ticket.Identifier != "other-worker" {
			t.Fatalf("expected identifier to be preserved, got %q", ticket.Identifier)
		}
	case err := <-errCh:
		if err != nil {
			t.Fatalf("connectAndListen returned error: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for websocket close")
	}
}

func TestWSClientFiltersTicketEventsByProjectKey(t *testing.T) {
	// WebSocket 이벤트도 polling과 동일하게 projectKey 범위 밖 티켓을 채널에 전달하지 않는다.
	const matchedTicketKey = "WORKS_AUTH_1"
	upgrader := websocket.Upgrader{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade failed: %v", err)
			return
		}
		defer conn.Close()

		if err := conn.WriteMessage(
			websocket.TextMessage,
			[]byte(`{"event":"ticket_ready","ticketKey":"LIVEAI_PREOPEN1_144","identifier":"ai-worker-1","timestamp":"2026-04-26T00:00:00.000Z"}`),
		); err != nil {
			t.Errorf("mismatched ticket write failed: %v", err)
			return
		}
		if err := conn.WriteMessage(
			websocket.TextMessage,
			[]byte(`{"event":"ticket_ready","ticketKey":"`+matchedTicketKey+`","identifier":"ai-worker-2","timestamp":"2026-04-26T00:00:00.000Z"}`),
		); err != nil {
			t.Errorf("matched ticket write failed: %v", err)
			return
		}

		closeMessage := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done")
		if err := conn.WriteControl(websocket.CloseMessage, closeMessage, time.Now().Add(time.Second)); err != nil {
			t.Errorf("close write failed: %v", err)
		}
	}))
	defer server.Close()

	appConfig := testutil.Config(server.URL)
	appConfig.ProjectKey = "WORKS_AUTH"
	client := NewWSClient(appConfig)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- client.connectAndListen(ctx)
	}()

	select {
	case ticket := <-client.TicketCh():
		if ticket.TicketKey != matchedTicketKey {
			t.Fatalf("expected only matched ticket, got %s", ticket.TicketKey)
		}
		if ticket.Identifier != "ai-worker-2" {
			t.Fatalf("expected matched ticket identifier, got %s", ticket.Identifier)
		}
	case err := <-errCh:
		t.Fatalf("connectAndListen returned before matched ticket: %v", err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for matched websocket ticket")
	}
}
