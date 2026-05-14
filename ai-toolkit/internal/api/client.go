package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"ai-mvp/ai-toolkit/internal/config"
	"ai-mvp/ai-toolkit/internal/logging"
	"ai-mvp/ai-toolkit/internal/model"
)

// ─────────────────────────────────────────────────────
// api.go — Agent REST API 클라이언트
// ─────────────────────────────────────────────────────

// HTTP 응답 최대 크기 (1MB) — 비정상적으로 큰 응답에 의한 OOM 방지
const maxResponseSize = 1 * 1024 * 1024

// httpClient 는 타임아웃이 설정된 공유 HTTP 클라이언트
var httpClient = &http.Client{
	Timeout: 10 * time.Second,
}

// fetchRunningTickets 는 서버에서 실행 대기 중인 티켓 목록을 조회한다.
// POST /agent/running-tickets 를 호출하며, 인증 헤더를 포함한다.
// ctx 를 통해 요청을 즉시 취소할 수 있다 (graceful shutdown 시 사용).
func FetchRunningTickets(ctx context.Context, appConfig *config.AppConfig) ([]model.RunningTicket, error) {
	return fetchTickets(ctx, appConfig, "/agent/running-tickets", model.TicketModeRun)
}

// fetchPlanningTickets 는 서버에서 계획 작성 대기 중인 티켓 목록을 조회한다.
// RUN 폴링과 동일한 인증/응답 구조를 사용하되 mode를 plan으로 표시한다.
func FetchPlanningTickets(ctx context.Context, appConfig *config.AppConfig) ([]model.RunningTicket, error) {
	return fetchTickets(ctx, appConfig, "/agent/planning-tickets", model.TicketModePlan)
}

// FetchCodeReviewTickets 는 서버에서 코드 리뷰 대기 중인 티켓 목록을 조회한다.
// PLAN 폴링과 동일한 인증/응답 구조를 사용하되 mode를 review로 표시한다.
func FetchCodeReviewTickets(ctx context.Context, appConfig *config.AppConfig) ([]model.RunningTicket, error) {
	return fetchTickets(ctx, appConfig, "/agent/code-review-tickets", model.TicketModeReview)
}

// fetchTickets 는 실행 모드별 Agent 티켓 목록 API를 공통 처리한다.
func fetchTickets(ctx context.Context, appConfig *config.AppConfig, path string, mode string) ([]model.RunningTicket, error) {
	url := appConfig.APIURL + path

	// POST 요청 생성 (빈 body) — context를 포함하여 종료 시그널 시 즉시 취소 가능
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer([]byte("{}")))
	if err != nil {
		return nil, fmt.Errorf("요청 생성 실패: %w", err)
	}

	// 헤더 설정
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-user-hp", appConfig.UserHP)
	req.Header.Set("x-user-key", appConfig.UserKey)

	// API 호출
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("API 호출 실패 (%s): %w", url, err)
	}
	defer resp.Body.Close()

	// 응답 body 읽기 — io.LimitReader로 크기를 제한하여 OOM 방지
	// maxResponseSize+1 바이트까지 읽어서 초과 여부를 판별한다
	limitedReader := io.LimitReader(resp.Body, maxResponseSize+1)
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		return nil, fmt.Errorf("응답 읽기 실패: %w", err)
	}

	// 응답이 최대 크기를 초과했는지 확인
	if int64(len(body)) > maxResponseSize {
		return nil, fmt.Errorf("응답 크기가 제한(%d bytes)을 초과했습니다", maxResponseSize)
	}

	// HTTP 상태 코드 확인
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("API 응답 오류 (상태: %d): %s", resp.StatusCode, string(body))
	}

	// JSON 파싱
	var ticketResp model.RunningTicketResponse
	if err := json.Unmarshal(body, &ticketResp); err != nil {
		return nil, fmt.Errorf("응답 JSON 파싱 실패: %w", err)
	}

	// success 필드 확인
	if !ticketResp.Success {
		return nil, fmt.Errorf("API 응답 실패 (success=false)")
	}

	for i := range ticketResp.Data {
		ticketResp.Data[i].Mode = mode
	}

	return filterTicketsByProjectKey(appConfig, ticketResp.Data), nil
}

// filterTicketsByProjectKey 는 로컬 .ai-toolkit.json projectKey 범위 밖 티켓을 제거한다.
func filterTicketsByProjectKey(appConfig *config.AppConfig, tickets []model.RunningTicket) []model.RunningTicket {
	if appConfig.ProjectKey == "" {
		return tickets
	}

	filtered := make([]model.RunningTicket, 0, len(tickets))
	for _, ticket := range tickets {
		if appConfig.ShouldProcessTicketKey(ticket.TicketKey) {
			filtered = append(filtered, ticket)
			continue
		}
		logging.Info(
			"projectKey 불일치 티켓 스킵: ticketKey='%s', projectKey='%s'",
			ticket.TicketKey,
			appConfig.ProjectKey,
		)
	}
	return filtered
}

// pickupTicket 은 티켓 선점을 시도하고 AI 프로세스 시작 가능 여부를 반환한다.
//
// 변경 이력:
// - 기존: cmd.Start() 이후 비동기 goroutine에서 호출 → 반환값 무시
// - 개선: cmd.Start() 이전 동기 호출 → claimed=true일 때만 프로세스 시작
//
// 같은 프로젝트에 여러 ai-toolkit 인스턴스가 동시에 같은 이벤트를 수신해도
// 백엔드의 PostgreSQL 행 레벨 잠금(UPDATE WHERE status IN ('open','backlog'))으로
// 정확히 하나의 인스턴스만 claimed=true를 받는다.
//
// 반환값:
//   - (true, nil)  : 선점 성공 → AI 프로세스 시작 가능
//   - (false, nil) : 다른 인스턴스가 이미 선점 → 프로세스 시작 불필요
//   - (false, err) : API 호출 실패 → 에러 처리 필요
func PickupTicket(ctx context.Context, appConfig *config.AppConfig, ticketKey string) (model.PickupResult, error) {
	return pickupTicketByPath(ctx, appConfig, ticketKey, "/agent/pickup-ticket")
}

// pickupPlanTicket 은 계획 작성 작업을 큐 상태만으로 선점한다.
func PickupPlanTicket(ctx context.Context, appConfig *config.AppConfig, ticketKey string) (model.PickupResult, error) {
	return pickupTicketByPath(ctx, appConfig, ticketKey, "/agent/pickup-plan-ticket")
}

// PickupCodeReviewTicket 은 코드 리뷰 작업을 큐 상태만으로 선점한다.
func PickupCodeReviewTicket(ctx context.Context, appConfig *config.AppConfig, ticketKey string) (model.PickupResult, error) {
	return pickupTicketByPath(ctx, appConfig, ticketKey, "/agent/pickup-code-review-ticket")
}

// pickupTicketByPath 는 RUN/PLAN pickup API의 공통 응답 shape를 처리한다.
func pickupTicketByPath(ctx context.Context, appConfig *config.AppConfig, ticketKey string, path string) (model.PickupResult, error) {
	if !appConfig.ShouldProcessTicketKey(ticketKey) {
		logging.Info(
			"projectKey 불일치로 pickup API 호출 스킵: ticketKey='%s', projectKey='%s'",
			ticketKey,
			appConfig.ProjectKey,
		)
		return model.PickupResult{
			Claimed: false,
			Reason:  model.PickupReasonProjectMismatch,
		}, nil
	}

	url := appConfig.APIURL + path

	// JSON body 구성
	bodyStr := fmt.Sprintf(`{"ticketKey":"%s"}`, ticketKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBufferString(bodyStr))
	if err != nil {
		return model.PickupResult{}, fmt.Errorf("pickup 요청 생성 실패: %w", err)
	}

	// 인증 헤더 설정 (기존 fetchRunningTickets와 동일)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-user-hp", appConfig.UserHP)
	req.Header.Set("x-user-key", appConfig.UserKey)

	resp, err := httpClient.Do(req)
	if err != nil {
		return model.PickupResult{}, fmt.Errorf("pickup API 호출 실패 (%s): %w", url, err)
	}
	defer resp.Body.Close()

	// 응답 body 읽기
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512))
	if err != nil {
		return model.PickupResult{}, fmt.Errorf("pickup 응답 읽기 실패: %w", err)
	}

	// 응답 상태 확인
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return model.PickupResult{}, fmt.Errorf("pickup API 응답 오류 (상태: %d): %s", resp.StatusCode, string(body))
	}

	// 응답 JSON 파싱 — data.claimed 필드로 선점 성공 여부 판별
	var pickupResp model.PickupTicketResponse
	if err := json.Unmarshal(body, &pickupResp); err != nil {
		return model.PickupResult{}, fmt.Errorf("pickup 응답 JSON 파싱 실패: %w", err)
	}

	if !pickupResp.Success {
		return model.PickupResult{}, fmt.Errorf("pickup API 응답 실패 (success=false): %s", string(body))
	}
	if pickupResp.Data.Claimed == nil {
		return model.PickupResult{}, fmt.Errorf("pickup 응답 형식 오류: data.claimed 필드가 없습니다: %s", string(body))
	}

	return model.PickupResult{
		Claimed: *pickupResp.Data.Claimed,
		Reason:  pickupResp.Data.Reason,
	}, nil
}

// completePlanTicket 은 계획 프로세스가 정상 종료된 뒤 백엔드에 정리를 요청한다.
// 백엔드는 is_make_plan=false 전환과 plan_ticket dequeue를 수행한다.
func CompletePlanTicket(ctx context.Context, appConfig *config.AppConfig, ticketKey string) error {
	return completeCommentOnlyTicketByPath(ctx, appConfig, ticketKey, "/agent/complete-plan-ticket", "complete-plan")
}

// CompleteCodeReviewTicket 은 코드 리뷰 프로세스가 정상 종료된 뒤 백엔드에 정리를 요청한다.
// 백엔드는 is_code_review=false 전환과 code_review_ticket dequeue를 수행한다.
func CompleteCodeReviewTicket(ctx context.Context, appConfig *config.AppConfig, ticketKey string) error {
	return completeCommentOnlyTicketByPath(ctx, appConfig, ticketKey, "/agent/complete-code-review-ticket", "complete-code-review")
}

// completeCommentOnlyTicketByPath 는 add_comment 기반 작업 완료 API의 공통 응답 shape를 처리한다.
func completeCommentOnlyTicketByPath(
	ctx context.Context,
	appConfig *config.AppConfig,
	ticketKey string,
	path string,
	label string,
) error {
	url := appConfig.APIURL + path

	bodyBytes, err := json.Marshal(map[string]string{
		"ticketKey": ticketKey,
	})
	if err != nil {
		return fmt.Errorf("%s 요청 JSON 직렬화 실패: %w", label, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return fmt.Errorf("%s 요청 생성 실패: %w", label, err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-user-hp", appConfig.UserHP)
	req.Header.Set("x-user-key", appConfig.UserKey)

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s API 호출 실패 (%s): %w", label, url, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 512))
	if err != nil {
		return fmt.Errorf("%s 응답 읽기 실패: %w", label, err)
	}

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("%s API 응답 오류 (상태: %d): %s", label, resp.StatusCode, string(respBody))
	}

	var apiResp struct {
		Success bool `json:"success"`
		Data    struct {
			OK bool `json:"ok"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBody, &apiResp); err != nil {
		return fmt.Errorf("%s 응답 JSON 파싱 실패: %w", label, err)
	}
	if !apiResp.Success || !apiResp.Data.OK {
		return fmt.Errorf("%s API 응답 실패: %s", label, string(respBody))
	}

	return nil
}

// FetchConfigInfo 는 서버에서 ai-toolkit 클라이언트 설정 정보를 조회한다.
//
// 엔드포인트: GET /agent/configInfo
// 인증: x-user-hp / x-user-key 헤더 (기존 인증 방식과 동일)
//
// 반환값:
//   - (AgentConfigInfo, nil): 조회 성공 — 서버가 요구하는 버전 정보 포함
//   - (AgentConfigInfo{}, err): 네트워크 오류, 인증 실패, 파싱 실패 등
//
// 주요 사용 시나리오:
//   - ai-toolkit 시작 시 config 로드 직후 호출하여 클라이언트 버전 호환성 검증
func FetchConfigInfo(ctx context.Context, appConfig *config.AppConfig) (model.AgentConfigInfo, error) {
	url := appConfig.APIURL + "/agent/configInfo"

	// GET 요청 생성 — context를 포함하여 종료 시그널 시 즉시 취소 가능
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return model.AgentConfigInfo{}, fmt.Errorf("configInfo 요청 생성 실패: %w", err)
	}

	// 인증 헤더 설정 (기존 fetchTickets와 동일한 헤더)
	// GET 요청이므로 Content-Type 헤더는 불필요 — 인증 헤더만 포함
	req.Header.Set("x-user-hp", appConfig.UserHP)
	req.Header.Set("x-user-key", appConfig.UserKey)

	// API 호출
	resp, err := httpClient.Do(req)
	if err != nil {
		return model.AgentConfigInfo{}, fmt.Errorf("configInfo API 호출 실패 (%s): %w", url, err)
	}
	defer resp.Body.Close()

	// 응답 body 읽기 (소용량 응답이므로 512바이트로 제한)
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 512))
	if err != nil {
		return model.AgentConfigInfo{}, fmt.Errorf("configInfo 응답 읽기 실패: %w", err)
	}

	// HTTP 상태 코드 확인
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return model.AgentConfigInfo{}, fmt.Errorf("configInfo API 응답 오류 (상태: %d): %s", resp.StatusCode, string(respBody))
	}

	// JSON 파싱
	var configInfoResp model.AgentConfigInfoResponse
	if err := json.Unmarshal(respBody, &configInfoResp); err != nil {
		return model.AgentConfigInfo{}, fmt.Errorf("configInfo 응답 JSON 파싱 실패: %w", err)
	}

	// success 필드 확인
	if !configInfoResp.Success {
		return model.AgentConfigInfo{}, fmt.Errorf("configInfo API 응답 실패 (success=false): %s", string(respBody))
	}

	return configInfoResp.Data, nil
}

// ReleaseRunTicketLock 은 RUN 프로세스 종료 후 backend에 processing 락 해제를 요청한다.
func ReleaseRunTicketLock(ctx context.Context, appConfig *config.AppConfig, ticketKey string) error {
	url := appConfig.APIURL + "/agent/release-run-ticket-lock"

	bodyBytes, err := json.Marshal(map[string]string{
		"ticketKey": ticketKey,
	})
	if err != nil {
		return fmt.Errorf("release-run-lock 요청 JSON 직렬화 실패: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return fmt.Errorf("release-run-lock 요청 생성 실패: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-user-hp", appConfig.UserHP)
	req.Header.Set("x-user-key", appConfig.UserKey)

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("release-run-lock API 호출 실패 (%s): %w", url, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 512))
	if err != nil {
		return fmt.Errorf("release-run-lock 응답 읽기 실패: %w", err)
	}

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("release-run-lock API 응답 오류 (상태: %d): %s", resp.StatusCode, string(respBody))
	}

	var apiResp struct {
		Success bool `json:"success"`
		Data    struct {
			OK bool `json:"ok"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBody, &apiResp); err != nil {
		return fmt.Errorf("release-run-lock 응답 JSON 파싱 실패: %w", err)
	}
	if !apiResp.Success || !apiResp.Data.OK {
		return fmt.Errorf("release-run-lock API 응답 실패: %s", string(respBody))
	}

	return nil
}

// reportRunEvent 는 AI Toolkit 실행 중 발생한 실패/건너뜀 이벤트를 백엔드에 보고한다.
//
// 백엔드는 이 요청을 수신하여 해당 사용자에게 SYSTEM 알림을 생성하고
// Socket.io를 통해 프론트엔드에 실시간으로 전달한다.
// 프론트엔드는 sonner 토스트로 이벤트를 사용자에게 표시한다.
//
// eventType:
//   - "skip"  : 다른 인스턴스가 이미 선점하여 실행을 건너뜀 (정보성)
//   - "error" : 픽업 API 실패, 프로세스 시작/종료 오류 등 실제 오류
//
// 이 함수는 best-effort(최선 시도)로 동작한다 — 보고 실패 시 경고 로그를 남기고 무시한다.
func ReportRunEvent(ctx context.Context, appConfig *config.AppConfig, ticketKey, ticketMode, eventType, message string) {
	url := appConfig.APIURL + "/agent/report-run-event"

	// [DEBUG] 1단계: reportRunEvent 호출 시작 로그
	logging.Info("[DEBUG][reportRunEvent] 호출 시작 — ticketKey='%s', ticketMode='%s', eventType='%s', message='%s', url='%s'",
		ticketKey, ticketMode, eventType, message, url)

	// 메시지에 특수 문자가 있을 수 있으므로 JSON 직렬화 사용
	bodyBytes, err := json.Marshal(map[string]string{
		"ticketKey":  ticketKey,
		"ticketMode": ticketMode,
		"eventType":  eventType,
		"message":    message,
	})
	if err != nil {
		logging.Info("[DEBUG][reportRunEvent] JSON 직렬화 실패 (ticketKey='%s'): %v", ticketKey, err)
		return
	}
	logging.Info("[DEBUG][reportRunEvent] 요청 body: %s", string(bodyBytes))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(bodyBytes))
	if err != nil {
		logging.Info("[DEBUG][reportRunEvent] 요청 생성 실패 (ticketKey='%s'): %v", ticketKey, err)
		return
	}

	// 기존 pickup API와 동일한 HeaderAuth 사용
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-user-hp", appConfig.UserHP)
	req.Header.Set("x-user-key", appConfig.UserKey)

	// [DEBUG] 2단계: 인증 헤더 확인 (키 앞 4자리만 노출)
	maskedKey := appConfig.UserKey
	if len(maskedKey) > 4 {
		maskedKey = maskedKey[:4] + "****"
	}
	logging.Info("[DEBUG][reportRunEvent] 인증 헤더 — x-user-hp='%s', x-user-key='%s'",
		appConfig.UserHP, maskedKey)

	resp, err := httpClient.Do(req)
	if err != nil {
		logging.Info("[DEBUG][reportRunEvent] HTTP 호출 실패 (ticketKey='%s'): %v", ticketKey, err)
		return
	}
	defer resp.Body.Close()

	// [DEBUG] 3단계: 응답 상태 및 body 로그
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		logging.Info("[DEBUG][reportRunEvent] 응답 오류 (ticketKey='%s', status=%d): %s",
			ticketKey, resp.StatusCode, string(respBody))
	} else {
		logging.Info("[DEBUG][reportRunEvent] 응답 성공 (ticketKey='%s', status=%d): %s",
			ticketKey, resp.StatusCode, string(respBody))
	}
}
