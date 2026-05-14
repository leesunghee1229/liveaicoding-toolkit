package model

// ─────────────────────────────────────────────────────
// types.go — API 응답 및 설정 파일 구조체 정의
// ─────────────────────────────────────────────────────

const (
	// TicketModeRun 은 기존 구현 작업 실행 모드이다.
	TicketModeRun = "run"
	// TicketModePlan 은 작업 계획 댓글 작성 전용 모드이다.
	TicketModePlan = "plan"
	// TicketModeReview 는 코드 리뷰 댓글 작성 전용 모드이다.
	TicketModeReview = "review"
	// PickupReasonAlreadyClaimed 는 같은 티켓이 이미 다른 인스턴스에 의해 선점된 상태다.
	PickupReasonAlreadyClaimed = "already-claimed"
	// PickupReasonIdentifierBusy 는 같은 identifier의 다른 작업이 이미 실행 중인 상태다.
	PickupReasonIdentifierBusy = "identifier-busy"
	// PickupReasonNotRunnable 는 티켓 상태 변경 등으로 더 이상 실행 조건을 충족하지 않는 상태다.
	PickupReasonNotRunnable = "not-runnable"
	// PickupReasonProjectMismatch 는 로컬 projectKey 설정과 ticketKey prefix가 맞지 않는 상태다.
	PickupReasonProjectMismatch = "project-mismatch"
)

// NormalizeTicketMode treats an empty mode as the existing RUN mode for backward compatibility.
func NormalizeTicketMode(mode string) string {
	if mode == TicketModePlan || mode == TicketModeReview {
		return mode
	}
	return TicketModeRun
}

// IsCommentResultMode 는 최종 결과를 complete_ticket 대신 티켓 댓글/별도 완료 API로 정리하는 모드인지 확인한다.
// plan 모드는 본문 append 후 complete-plan API로 정리하고,
// review 모드는 필요 시 파일 수정과 커밋까지 수행한 뒤 add_comment와 complete-code-review API로 정리한다.
func IsCommentResultMode(mode string) bool {
	switch NormalizeTicketMode(mode) {
	case TicketModePlan, TicketModeReview:
		return true
	default:
		return false
	}
}

// IsPlanTicketMode 는 작업 계획 작성 전용 모드인지 확인한다.
func IsPlanTicketMode(mode string) bool {
	return NormalizeTicketMode(mode) == TicketModePlan
}

// IsReviewTicketMode 는 코드 리뷰 댓글 작성 전용 모드인지 확인한다.
func IsReviewTicketMode(mode string) bool {
	return NormalizeTicketMode(mode) == TicketModeReview
}

// RunningTicketResponse 는 POST /agent/running-tickets API의 전체 응답 구조
type RunningTicketResponse struct {
	Success   bool            `json:"success"`   // API 호출 성공 여부
	Data      []RunningTicket `json:"data"`      // 실행 대기 중인 티켓 목록
	Timestamp string          `json:"timestamp"` // 서버 응답 시각 (ISO 8601)
}

// RunningTicket 는 개별 실행 대기 티켓 정보
type RunningTicket struct {
	TicketKey string `json:"ticketKey"` // 티켓 고유 키 (예: "WORKS1_GRP1_2")
	// Mode는 ai-toolkit 내부 실행 모드이다. 빈 값은 하위 호환을 위해 run으로 처리한다.
	Mode string `json:"mode,omitempty"`
	// Identifier는 티켓이 사용할 AI 워커 식별자/실행 그룹 키이다.
	// 로컬 설정값과 비교하지 않지만, 빈 값이면 실행하지 않는다.
	Identifier string `json:"identifier"`
	// Run 실행 시 선택된 AI 모델 이름 (없으면 빈 문자열)
	// 예: "claude-sonnet-4-6", "gpt-5.2"
	AiModel string `json:"aiModel"`
	// Run 실행 시 선택된 effort 레벨 (없으면 빈 문자열)
	// Claude: low | medium | high | xhigh | max
	// Copilot: low | medium | high | xhigh
	// Codex: low | medium | high | xhigh
	AiEffort string `json:"aiEffort"`
}

// AgentTicketEvent 는 WebSocket으로 수신되는 이벤트 구조체
// 서버의 Redis Pub/Sub → agent-ws → WebSocket을 통해 JSON으로 전달된다.
//
// 이벤트 타입:
// - "ticket_ready": 새 티켓 준비 완료 이벤트
// - "ticket_plan_requested": 작업 계획 작성 요청 이벤트
// - "ticket_code_review_requested": 코드 리뷰 요청 이벤트
// - "subscriber_status": Redis subscriber 상태 알림 (reconnecting/ready/disconnected)
type AgentTicketEvent struct {
	Event            string `json:"event"`      // 이벤트 타입 ("ticket_ready" 또는 "subscriber_status")
	TicketKey        string `json:"ticketKey"`  // 티켓 고유 키 (예: "WORKS1_GRP1_2") — ticket_ready에서 사용
	Timestamp        string `json:"timestamp"`  // 이벤트 발생 시각 (ISO 8601)
	SubscriberStatus string `json:"status"`     // [개선] Redis subscriber 상태 — subscriber_status에서 사용
	Identifier       string `json:"identifier"` // 계획 작업을 담당할 AI 워커 식별자
	// Run 실행 시 선택된 AI 모델 이름 (없으면 빈 문자열 또는 null → 빈 문자열로 매핑)
	// 백엔드의 AgentTicketReadyPayload.aiModel 필드와 대응
	AiModel string `json:"aiModel"`
	// Run 실행 시 선택된 effort 레벨 (없으면 빈 문자열 또는 null → 빈 문자열로 매핑)
	// 백엔드의 AgentTicketReadyPayload.aiEffort 필드와 대응
	AiEffort string `json:"aiEffort"`
}

// PickupTicketData 는 POST /agent/pickup-ticket 응답의 data 필드 구조
type PickupTicketData struct {
	// Claimed가 true이면 이 인스턴스가 티켓을 선점한 것 → AI 프로세스 시작 가능
	// Claimed가 false이면 다른 인스턴스가 이미 선점 → 프로세스 시작 불필요
	// 포인터로 선언하여 응답 shape 오류로 claimed 필드가 누락된 경우를 감지한다.
	Claimed *bool `json:"claimed"`
	// Reason은 claimed=false일 때 선점 불가 사유를 전달한다.
	Reason string `json:"reason"`
}

// PickupTicketResponse 는 POST /agent/pickup-ticket 응답 전체 구조
type PickupTicketResponse struct {
	Success bool             `json:"success"` // API 호출 성공 여부
	Data    PickupTicketData `json:"data"`    // 선점 결과
}

// PickupResult 는 ai-toolkit 내부에서 사용하는 선점 결과 구조체다.
type PickupResult struct {
	Claimed bool
	Reason  string
}

// AgentConfigInfo 는 GET /agent/configInfo API 응답의 data 필드 구조체다.
// 서버가 현재 ai-toolkit 클라이언트에게 요구하는 설정 정보를 담는다.
//
// 현재는 버전 정보만 포함하지만, 향후 서버-클라이언트 간 협상이 필요한
// 다른 설정 정보(예: 지원 기능 목록 등)도 이 구조체에 추가할 수 있다.
type AgentConfigInfo struct {
	// Version 은 서버가 요구하는 ai-toolkit 클라이언트 버전 문자열이다.
	// ai-toolkit의 version.Version 상수와 정확히 일치해야 실행이 허용된다.
	// JSON 키: "version" (백엔드 AgentConfigInfoResponseDto.version 필드와 대응)
	Version string `json:"version"`
}

// AgentConfigInfoResponse 는 GET /agent/configInfo API 응답 전체 구조체다.
type AgentConfigInfoResponse struct {
	Success bool            `json:"success"` // API 호출 성공 여부
	Data    AgentConfigInfo `json:"data"`    // 서버 설정 정보
}
