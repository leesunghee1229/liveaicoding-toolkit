package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ai-mvp/ai-toolkit/internal/config"
)

func TestCallToolSendsToolsCallWithHeaderAuth(t *testing.T) {
	var captured struct {
		Method string `json:"method"`
		Params struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		} `json:"params"`
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("x-user-hp") != "01000000000" {
			t.Fatalf("missing x-user-hp header: %s", r.Header.Get("x-user-hp"))
		}
		if r.Header.Get("x-user-key") != "test-key" {
			t.Fatalf("missing x-user-key header: %s", r.Header.Get("x-user-key"))
		}
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`))
	}))
	defer server.Close()

	client := New()
	err := client.CallTool(context.Background(), &config.AppConfig{
		MCPURL:  server.URL + "/mcp?x-user-key=must-not-be-logged",
		UserHP:  "01000000000",
		UserKey: "test-key",
	}, "complete_ticket", map[string]string{
		"ticketKey": "LIVEAI_PREOPEN1_116",
		"body":      "테스트 동작 완료",
	})
	if err != nil {
		t.Fatalf("CallTool returned error: %v", err)
	}

	if captured.Method != "tools/call" {
		t.Fatalf("method = %s, want tools/call", captured.Method)
	}
	if captured.Params.Name != "complete_ticket" {
		t.Fatalf("tool name = %s, want complete_ticket", captured.Params.Name)
	}
	if captured.Params.Arguments["body"] != "테스트 동작 완료" {
		t.Fatalf("body argument = %s", captured.Params.Arguments["body"])
	}
}

func TestCallToolAcceptsSSEResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message\n"))
		_, _ = w.Write([]byte(`data: {"jsonrpc":"2.0","id":1,"result":{"content":[]}}` + "\n\n"))
	}))
	defer server.Close()

	client := New()
	err := client.CallTool(context.Background(), &config.AppConfig{
		MCPURL:  server.URL,
		UserHP:  "01000000000",
		UserKey: "test-key",
	}, "add_comment", map[string]string{
		"ticketKey": "LIVEAI_PREOPEN1_116",
		"body":      "테스트 동작 완료",
	})
	if err != nil {
		t.Fatalf("CallTool returned error: %v", err)
	}
}

func TestCallToolErrorMasksQuerySecret(t *testing.T) {
	client := New()
	err := client.CallTool(context.Background(), &config.AppConfig{
		MCPURL:  "http://127.0.0.1:1/mcp?x-user-key=secret-value",
		UserHP:  "01000000000",
		UserKey: "test-key",
	}, "add_comment", map[string]string{
		"ticketKey": "LIVEAI_PREOPEN1_116",
		"body":      "테스트 동작 완료",
	})
	if err == nil {
		t.Fatal("expected connection error")
	}
	if strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("error leaked query secret: %v", err)
	}
}

func TestCallToolMasksSecretEchoedInHTTPErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream failed: "+r.URL.RawQuery+"&access_token=body-secret", http.StatusBadGateway)
	}))
	defer server.Close()

	client := New()
	err := client.CallTool(context.Background(), &config.AppConfig{
		MCPURL:  server.URL + "/mcp?x-user-key=query-secret",
		UserHP:  "01000000000",
		UserKey: "test-key",
	}, "add_comment", map[string]string{
		"ticketKey": "LIVEAI_PREOPEN1_116",
		"body":      "테스트 동작 완료",
	})
	if err == nil {
		t.Fatal("expected HTTP error")
	}
	if strings.Contains(err.Error(), "query-secret") || strings.Contains(err.Error(), "body-secret") {
		t.Fatalf("error leaked secret from response body: %v", err)
	}
}

func TestCallToolMasksSecretEchoedInJSONRPCError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"bad url http://example.test/mcp?x-user-key=json-secret&api_key=api-secret"}}`))
	}))
	defer server.Close()

	client := New()
	err := client.CallTool(context.Background(), &config.AppConfig{
		MCPURL:  server.URL + "/mcp?x-user-key=query-secret",
		UserHP:  "01000000000",
		UserKey: "test-key",
	}, "add_comment", map[string]string{
		"ticketKey": "LIVEAI_PREOPEN1_116",
		"body":      "테스트 동작 완료",
	})
	if err == nil {
		t.Fatal("expected JSON-RPC error")
	}
	if strings.Contains(err.Error(), "json-secret") ||
		strings.Contains(err.Error(), "api-secret") ||
		strings.Contains(err.Error(), "query-secret") {
		t.Fatalf("error leaked secret from JSON-RPC error: %v", err)
	}
}

func TestCallToolTreatsMCPIsErrorResultAsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"isError":true,"content":[{"type":"text","text":"failed"}]}}`))
	}))
	defer server.Close()

	client := New()
	err := client.CallTool(context.Background(), &config.AppConfig{
		MCPURL:  server.URL,
		UserHP:  "01000000000",
		UserKey: "test-key",
	}, "complete_ticket", map[string]string{
		"ticketKey": "LIVEAI_PREOPEN1_116",
		"body":      "테스트 동작 완료",
	})
	if err == nil {
		t.Fatal("expected isError=true response to return error")
	}
	if !strings.Contains(err.Error(), "isError=true") {
		t.Fatalf("error = %v, want isError=true message", err)
	}
}
