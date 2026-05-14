package mcpclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"ai-mvp/ai-toolkit/internal/config"
)

// Streamable HTTP MCP 응답 최대 크기.
// MCP 도구 호출 결과는 작아야 하므로 1MB로 제한하여 비정상 응답에 따른 메모리 사용을 막는다.
const maxMCPResponseSize = 1 * 1024 * 1024

var requestID atomic.Int64
var sensitiveQueryPattern = regexp.MustCompile(`(?i)(x-user-key|bearer_token|access_token|api_key|token)=([^&\s"'<>,}]+)`)

// Client 는 Streamable HTTP MCP /mcp 엔드포인트에 JSON-RPC tools/call 요청을 보내는 경량 클라이언트다.
type Client struct {
	httpClient *http.Client
}

// New 는 기본 타임아웃이 적용된 MCP 클라이언트를 생성한다.
func New() *Client {
	return &Client{
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// CallTool 은 MCP tools/call JSON-RPC 요청을 전송한다.
//
// 인증은 ai-toolkit의 기존 HeaderAuth와 동일하게 x-user-hp/x-user-key 헤더로 전달한다.
// URL query에 인증키가 들어있을 수 있으므로 오류 메시지에는 전체 URL을 포함하지 않는다.
func (c *Client) CallTool(
	ctx context.Context,
	appConfig *config.AppConfig,
	toolName string,
	arguments map[string]string,
) error {
	if c == nil || c.httpClient == nil {
		return fmt.Errorf("MCP 클라이언트가 초기화되지 않았습니다")
	}
	mcpURL := strings.TrimSpace(appConfig.MCPURL)
	if mcpURL == "" {
		return fmt.Errorf("MCP URL이 설정되어 있지 않습니다")
	}

	payload := jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      requestID.Add(1),
		Method:  "tools/call",
		Params: toolsCallParams{
			Name:      toolName,
			Arguments: arguments,
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("MCP tools/call 요청 직렬화 실패: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mcpURL, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return fmt.Errorf(
			"MCP tools/call 요청 생성 실패 (%s): %s",
			safeEndpointName(mcpURL),
			sanitizeMCPErrorMessage(err.Error(), mcpURL),
		)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("x-user-hp", appConfig.UserHP)
	req.Header.Set("x-user-key", appConfig.UserKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("MCP tools/call HTTP 호출 실패 (%s): %s", safeEndpointName(mcpURL), safeHTTPError(err, mcpURL))
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPResponseSize+1))
	if err != nil {
		return fmt.Errorf("MCP tools/call 응답 읽기 실패: %w", err)
	}
	if int64(len(respBody)) > maxMCPResponseSize {
		return fmt.Errorf("MCP tools/call 응답 크기가 제한(%d bytes)을 초과했습니다", maxMCPResponseSize)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf(
			"MCP tools/call 응답 오류 (상태: %d): %s",
			resp.StatusCode,
			sanitizeMCPErrorMessage(string(respBody), mcpURL),
		)
	}

	if err := validateJSONRPCResponse(resp.Header.Get("Content-Type"), respBody, mcpURL); err != nil {
		return fmt.Errorf("MCP tools/call 응답 검증 실패: %w", err)
	}
	return nil
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Method  string          `json:"method"`
	Params  toolsCallParams `json:"params"`
}

type toolsCallParams struct {
	Name      string            `json:"name"`
	Arguments map[string]string `json:"arguments"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *jsonRPCError   `json:"error"`
}

type toolCallResult struct {
	IsError bool `json:"isError"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func validateJSONRPCResponse(contentType string, body []byte, rawURL string) error {
	if strings.Contains(contentType, "text/event-stream") {
		return validateSSEResponse(body, rawURL)
	}
	return validateJSONResponse(body, rawURL)
}

func validateJSONResponse(body []byte, rawURL string) error {
	var parsed jsonRPCResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("JSON-RPC JSON 파싱 실패: %w", err)
	}
	return validateParsedResponse(parsed, rawURL)
}

// validateSSEResponse 는 Streamable HTTP MCP가 SSE로 반환하는 data 라인을 찾아 JSON-RPC 응답을 검증한다.
func validateSSEResponse(body []byte, rawURL string) error {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		if err := validateJSONResponse([]byte(data), rawURL); err != nil {
			return err
		}
		return nil
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("SSE 응답 스캔 실패: %w", err)
	}
	return fmt.Errorf("SSE 응답에 JSON-RPC data 이벤트가 없습니다")
}

func validateParsedResponse(parsed jsonRPCResponse, rawURL string) error {
	if parsed.Error != nil {
		return fmt.Errorf(
			"JSON-RPC error code=%d message=%s",
			parsed.Error.Code,
			sanitizeMCPErrorMessage(parsed.Error.Message, rawURL),
		)
	}
	if len(parsed.Result) == 0 {
		return fmt.Errorf("JSON-RPC result 필드가 없습니다")
	}
	var result toolCallResult
	if err := json.Unmarshal(parsed.Result, &result); err != nil {
		return fmt.Errorf("MCP tools/call result 파싱 실패: %w", err)
	}
	if result.IsError {
		return fmt.Errorf("MCP tools/call result가 isError=true를 반환했습니다")
	}
	return nil
}

// safeEndpointName 은 로그/오류에서 query 인증키가 노출되지 않도록 scheme/host/path만 남긴다.
func safeEndpointName(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "MCP endpoint"
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

func safeHTTPError(err error, rawURL string) string {
	if err == nil {
		return ""
	}
	return sanitizeMCPErrorMessage(err.Error(), rawURL)
}

// sanitizeMCPErrorMessage 는 MCP URL query 인증값이 로그/Backend 이벤트에 남지 않도록 오류 문자열을 정리한다.
// 프록시나 MCP 서버가 요청 URL을 응답 body/JSON-RPC error에 그대로 echo하는 경우까지 방어한다.
func sanitizeMCPErrorMessage(message string, rawURL string) string {
	sanitized := strings.ReplaceAll(message, rawURL, safeEndpointName(rawURL))
	return sensitiveQueryPattern.ReplaceAllString(sanitized, "$1=****")
}
