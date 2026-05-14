package wsclient

import (
	"context"
	"encoding/json"
	"math"
	"math/rand"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"ai-mvp/ai-toolkit/internal/config"
	"ai-mvp/ai-toolkit/internal/logging"
	"ai-mvp/ai-toolkit/internal/model"

	"github.com/gorilla/websocket"
)

// ─────────────────────────────────────────────────────
// ws_client.go — WebSocket 클라이언트
//
// 서버의 /agent-ws 엔드포인트에 연결하여 Redis Pub/Sub 메시지를
// 실시간으로 수신한다. 끊김 시 지수 백오프(+jitter)로 자동 재연결한다.
//
// [개선 사항]
// 1. read deadline 35초 → 45초로 확대 (네트워크 지연 및 서버 GC 대비)
// 2. exponential backoff에 ±20% jitter 추가 (thundering herd 방지)
// 3. 재연결 성공 시 reconnectedCh 채널로 main 루프에 알림 (즉시 폴링 트리거)
// 4. subscriber_status 이벤트 처리 (Redis subscriber 상태 알림)
// 5. 연결 메트릭 추적 (총 연결 수, 끊김 수, 연속 가동 시간)
// ─────────────────────────────────────────────────────

const (
	// 재연결 초기 지연 시간
	wsInitialBackoff = 1 * time.Second
	// 재연결 최대 지연 시간
	wsMaxBackoff = 30 * time.Second
	// [개선] 서버 ping 30초 + 여유 15초 — 기존 35초에서 45초로 확대
	// 이유: Node.js 이벤트 루프 드리프트(1-2초), 네트워크 지연(2-3초),
	// 서버 GC pause(1-2초)를 모두 커버하여 불필요한 타임아웃 끊김 방지
	defaultWSReadDeadline = 45 * time.Second
	// WebSocket control frame 응답 제한 시간
	wsControlWriteTimeout = 1 * time.Second
	// [개선] 티켓 채널 버퍼 크기 — 동시 수신 이벤트 처리용
	// 기존 16 → 32로 확대:
	//   - 동일 프로젝트에 여러 ai-toolkit 인스턴스가 배포된 경우 짧은 시간 내
	//     다수 이벤트가 도착할 수 있다.
	//   - RunTicket goroutine이 semaphore/mutex 경합으로 처리가 잠깐 늦어져도
	//     버퍼가 채워지지 않을 여유를 확보한다.
	//   - 60초 폴링 폴백이 보완하지만 드롭 로그와 지연을 최소화한다.
	ticketChannelBuffer = 32
	// [개선] 메트릭 로그 출력 간격 — 5분마다 연결 상태 요약 출력
	metricsLogInterval = 5 * time.Minute
)

// wsReadDeadline 은 테스트에서 짧게 조정할 수 있도록 변수로 둔다.
// 운영 기본값은 defaultWSReadDeadline 이다.
var wsReadDeadline = defaultWSReadDeadline

// wsMetrics 는 WebSocket 연결 상태를 추적하는 메트릭 구조체이다.
// 연결 빈도, 끊김 원인 등을 분석하여 안정성을 모니터링한다.
//
// [레이스 컨디션 수정]
//   - totalConnections / totalDisconnects: atomic.Int64 사용
//     → Start() goroutine(connectAndListen 호출)과 metricsLogger() goroutine이
//     동시에 읽기/쓰기를 수행하므로 원자적 연산 필요
//   - lastConnectedAt / lastDisconnectedAt: mu(RWMutex)로 보호
//     → time.Time은 원자적 연산 불가 → RWMutex 사용
//     → 쓰기: connectAndListen / Start goroutine (Lock)
//     → 읽기: metricsLogger goroutine (RLock)
type wsMetrics struct {
	// 카운터 필드: atomic.Int64 — goroutine 간 동기화 없이 안전한 읽기/쓰기 보장
	totalConnections atomic.Int64 // 총 연결 성공 횟수
	totalDisconnects atomic.Int64 // 총 끊김 횟수

	// 시각 필드: mu(RWMutex)로 보호 — time.Time은 원자적 연산 미지원
	mu                 sync.RWMutex // lastConnectedAt / lastDisconnectedAt 보호
	lastConnectedAt    time.Time    // 마지막 연결 성공 시각
	lastDisconnectedAt time.Time    // 마지막 끊김 시각
}

// recordConnection 은 연결 성공 시 카운터와 시각을 goroutine-safe하게 갱신한다.
func (m *wsMetrics) recordConnection() {
	m.totalConnections.Add(1)
	m.mu.Lock()
	m.lastConnectedAt = time.Now()
	m.mu.Unlock()
}

// recordDisconnect 는 끊김 발생 시 카운터와 시각을 goroutine-safe하게 갱신한다.
func (m *wsMetrics) recordDisconnect() {
	m.totalDisconnects.Add(1)
	m.mu.Lock()
	m.lastDisconnectedAt = time.Now()
	m.mu.Unlock()
}

// snapshot 은 메트릭 값을 goroutine-safe하게 스냅샷으로 반환한다.
// metricsLogger goroutine에서 읽기 전용으로 사용한다.
func (m *wsMetrics) snapshot() (totalConns, totalDisconns int64, connAt, discAt time.Time) {
	totalConns = m.totalConnections.Load()
	totalDisconns = m.totalDisconnects.Load()
	m.mu.RLock()
	connAt = m.lastConnectedAt
	discAt = m.lastDisconnectedAt
	m.mu.RUnlock()
	return
}

// WSClient 는 서버의 /agent-ws WebSocket 엔드포인트에 연결하는 클라이언트이다.
// Redis Pub/Sub에서 발행된 agent:ticket:ready 이벤트를 실시간으로 수신하여
// ticketCh 채널로 main 루프에 전달한다.
type WSClient struct {
	url           string                   // WebSocket 서버 URL (ws:// 또는 wss://)
	config        *config.AppConfig        // 인증 헤더용 설정
	ticketCh      chan model.RunningTicket // 수신된 티켓을 main 루프에 전달하는 채널
	reconnectedCh chan struct{}            // [개선] 재연결 성공 알림 — main 루프가 즉시 폴링 트리거
	subscriberCh  chan string              // [개선] Redis subscriber 상태 알림 (reconnecting/ready/disconnected)
	done          chan struct{}            // 종료 신호 채널
	connected     atomic.Bool              // 현재 연결 상태 추적 (goroutine-safe)
	metrics       wsMetrics                // [개선] 연결 메트릭 추적
}

// NewWSClient 는 새 WebSocket 클라이언트를 생성한다.
// Start()를 호출하기 전까지 연결을 시작하지 않는다.
func NewWSClient(config *config.AppConfig) *WSClient {
	return &WSClient{
		url:           config.WebSocketURL(),
		config:        config,
		ticketCh:      make(chan model.RunningTicket, ticketChannelBuffer),
		reconnectedCh: make(chan struct{}, 1),
		subscriberCh:  make(chan string, 4),
		done:          make(chan struct{}),
	}
}

// Start 는 WebSocket 연결을 시작하고 끊김 시 자동 재연결하는 루프를 실행한다.
// goroutine으로 호출해야 한다: go wsc.Start(ctx)
// context가 취소되거나 Close()가 호출되면 루프를 종료한다.
func (wsc *WSClient) Start(ctx context.Context) {
	consecutiveFailures := 0

	// [개선] 5분마다 연결 메트릭을 로그에 출력하는 goroutine
	go wsc.metricsLogger(ctx)

	for {
		// 종료 확인
		select {
		case <-ctx.Done():
			return
		case <-wsc.done:
			return
		default:
		}

		// WebSocket 연결 시도
		err := wsc.connectAndListen(ctx)
		wsc.connected.Store(false)

		if err != nil {
			consecutiveFailures++
			// [수정] 직접 필드 쓰기 → goroutine-safe helper 메서드 사용
			wsc.metrics.recordDisconnect()

			// [개선] jitter가 포함된 백오프 계산
			backoff := wsc.calcBackoff(consecutiveFailures)
			logging.Error("[WS] 연결 끊김 (실패 %d회): %v — %s 후 재연결", consecutiveFailures, err, backoff)

			// 백오프 대기 (종료 신호로 중단 가능)
			select {
			case <-time.After(backoff):
				// 백오프 완료 → 재연결 시도
			case <-ctx.Done():
				return
			case <-wsc.done:
				return
			}
		} else {
			// 정상 종료 (서버가 close 프레임 전송 — 배포 등)
			consecutiveFailures = 0
			// [수정] 직접 필드 쓰기 → goroutine-safe helper 메서드 사용
			wsc.metrics.recordDisconnect()
			logging.Info("[WS] 연결 정상 종료 — 1초 후 재연결")

			select {
			case <-time.After(wsInitialBackoff):
			case <-ctx.Done():
				return
			case <-wsc.done:
				return
			}
		}
	}
}

// TicketCh 는 수신된 티켓 이벤트를 읽기 전용 채널로 반환한다.
// main 루프의 select 문에서 사용한다.
func (wsc *WSClient) TicketCh() <-chan model.RunningTicket {
	return wsc.ticketCh
}

// ReconnectedCh 는 재연결 성공 알림을 읽기 전용 채널로 반환한다.
// [개선] main 루프가 이 채널에서 이벤트를 받으면 즉시 pollAndRun()을 호출하여
// 끊겨 있는 동안 놓친 이벤트를 보상한다.
func (wsc *WSClient) ReconnectedCh() <-chan struct{} {
	return wsc.reconnectedCh
}

// SubscriberCh 는 Redis subscriber 상태 알림을 읽기 전용 채널로 반환한다.
// [개선] 서버의 subscriber_status 이벤트를 수신하면 이 채널로 전달한다.
// "reconnecting": Redis subscriber 끊김 → 폴링 폴백 트리거 권장
// "ready": Redis subscriber 복구 완료
// "disconnected": 복구 불가 → 서버가 close frame을 보낼 예정
func (wsc *WSClient) SubscriberCh() <-chan string {
	return wsc.subscriberCh
}

// IsConnected 는 WebSocket 연결 상태를 반환한다.
func (wsc *WSClient) IsConnected() bool {
	return wsc.connected.Load()
}

// Close 는 WebSocket 클라이언트를 종료한다.
// Start() goroutine이 종료되도록 done 채널을 닫는다.
func (wsc *WSClient) Close() {
	select {
	case <-wsc.done:
		// 이미 닫힘
	default:
		close(wsc.done)
	}
}

// connectAndListen 은 WebSocket에 연결하고 메시지를 수신하는 단일 세션을 실행한다.
// 연결이 끊기거나 에러가 발생하면 반환한다.
func (wsc *WSClient) connectAndListen(ctx context.Context) error {
	// 인증 헤더 설정 (HeaderAuthGuard와 동일한 방식)
	header := http.Header{}
	header.Set("x-user-hp", wsc.config.UserHP)
	header.Set("x-user-key", wsc.config.UserKey)

	// WebSocket 다이얼 (context 전달 — 종료 시 즉시 취소)
	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
	}

	conn, _, err := dialer.DialContext(ctx, wsc.url, header)
	if err != nil {
		return err
	}
	defer conn.Close()

	wsc.connected.Store(true)
	// [수정] 직접 필드 쓰기 → goroutine-safe helper 메서드 사용 (레이스 컨디션 제거)
	wsc.metrics.recordConnection()
	logging.Info("[WS] 서버 연결 성공: %s", wsc.url)

	// [개선] 재연결 성공 알림 — main 루프가 즉시 폴링을 트리거하여
	// 끊겨 있는 동안 놓친 이벤트를 보상한다 (non-blocking 전송)
	// [수정] 직접 필드 읽기 → atomic Load 사용 (메트릭 helper와 동일하게 atomic.Int64.Load())
	if wsc.metrics.totalConnections.Load() > 1 {
		select {
		case wsc.reconnectedCh <- struct{}{}:
		default:
			// 채널이 이미 차있으면 스킵 (중복 알림 방지)
		}
	}

	// 서버는 30초마다 ping을 보낸다. 클라이언트는 ping 수신 시 read deadline을
	// 갱신하고 pong을 직접 응답해야 조용한 구간에서도 i/o timeout이 발생하지 않는다.
	conn.SetPingHandler(func(appData string) error {
		if err := conn.SetReadDeadline(time.Now().Add(wsReadDeadline)); err != nil {
			return err
		}
		return conn.WriteControl(
			websocket.PongMessage,
			[]byte(appData),
			time.Now().Add(wsControlWriteTimeout),
		)
	})

	// 향후 서버가 pong을 보내는 방식으로 바뀌어도 deadline 갱신이 유지되도록 한다.
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsReadDeadline))
	})

	// 초기 read deadline 설정
	if err := conn.SetReadDeadline(time.Now().Add(wsReadDeadline)); err != nil {
		return err
	}

	// 메시지 수신 루프
	for {
		// 종료 확인 (non-blocking)
		select {
		case <-ctx.Done():
			// graceful close 프레임 전송
			closeMsg := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "shutdown")
			_ = conn.WriteControl(websocket.CloseMessage, closeMsg, time.Now().Add(time.Second))
			return nil
		case <-wsc.done:
			closeMsg := websocket.FormatCloseMessage(websocket.CloseNormalClosure, "shutdown")
			_ = conn.WriteControl(websocket.CloseMessage, closeMsg, time.Now().Add(time.Second))
			return nil
		default:
		}

		// 메시지 읽기 (blocking — read deadline에 의해 타임아웃 가능)
		_, message, err := conn.ReadMessage()
		if err != nil {
			// 정상 종료인 경우 에러 없이 반환
			// [개선] 1012 (Service Restart) 코드도 정상 종료로 처리
			// — 서버가 Redis subscriber 끊김으로 인해 close frame을 보낸 경우
			if websocket.IsCloseError(err,
				websocket.CloseNormalClosure,
				websocket.CloseGoingAway,
				websocket.CloseServiceRestart,
			) {
				return nil
			}
			return err
		}

		// read deadline 갱신 — 메시지 수신 시마다 연결 유지 시간 리셋
		if err := conn.SetReadDeadline(time.Now().Add(wsReadDeadline)); err != nil {
			return err
		}

		// JSON 파싱 → 이벤트 타입에 따라 분기 처리
		var event model.AgentTicketEvent
		if err := json.Unmarshal(message, &event); err != nil {
			logging.Error("[WS] 메시지 파싱 실패: %v", err)
			continue
		}

		// [개선] subscriber_status 이벤트 처리 — Redis subscriber 상태 알림
		// 서버의 Redis subscriber가 끊기면 이 이벤트가 전송된다.
		// main 루프가 subscriberCh에서 "reconnecting"을 받으면 즉시 폴링 트리거
		if event.Event == "subscriber_status" {
			status := event.SubscriberStatus
			logging.Info("[WS] Redis subscriber 상태: %s", status)
			select {
			case wsc.subscriberCh <- status:
			default:
				// 채널이 가득 차면 스킵
			}
			continue
		}

		// ticket_ready / ticket_plan_requested / ticket_code_review_requested 이벤트만 처리
		if event.Event != "ticket_ready" &&
			event.Event != "ticket_plan_requested" &&
			event.Event != "ticket_code_review_requested" {
			logging.Debug("[WS] 알 수 없는 이벤트 타입: %s", event.Event)
			continue
		}

		// model.RunningTicket으로 변환하여 main 루프에 전달
		// aiModel/aiEffort는 백엔드 AgentTicketReadyPayload에서 전달된 값으로 채운다.
		// null JSON 값은 Go에서 빈 문자열("")로 역직렬화되며,
		// runner.go의 BuildCommand()에서 빈 문자열이면 해당 플래그를 생략한다.
		mode := model.TicketModeRun
		if event.Event == "ticket_plan_requested" {
			mode = model.TicketModePlan
		} else if event.Event == "ticket_code_review_requested" {
			mode = model.TicketModeReview
		}
		ticket := model.RunningTicket{
			TicketKey:  event.TicketKey,
			Mode:       mode,
			Identifier: event.Identifier,
			AiModel:    event.AiModel,
			AiEffort:   event.AiEffort,
		}
		if !wsc.config.ShouldProcessTicketKey(ticket.TicketKey) {
			logging.Info(
				"[WS] projectKey 불일치 티켓 스킵: ticketKey='%s', projectKey='%s'",
				ticket.TicketKey,
				wsc.config.ProjectKey,
			)
			continue
		}

		// 채널에 전송 (버퍼가 가득 차면 로그 경고 후 스킵)
		select {
		case wsc.ticketCh <- ticket:
			logging.Info("[WS] 티켓 수신: %s (mode=%s)", ticket.TicketKey, ticket.Mode)
		default:
			logging.Error("[WS] 티켓 채널 버퍼 초과 — 스킵: %s", ticket.TicketKey)
		}
	}
}

// calcBackoff 는 연속 실패 횟수에 따른 재연결 대기 시간을 계산한다.
// [개선] ±20% 랜덤 jitter를 추가하여 thundering herd 문제를 방지한다.
// 서버 재시작 시 모든 클라이언트가 동일한 시각에 재연결을 시도하면
// 연결 폭주(connection storm)가 발생하여 일부가 실패하고 다시 백오프하는 악순환이 생긴다.
// jitter로 재연결 시각을 분산시켜 서버 부하를 완화한다.
//
// 공식: min(initialBackoff * 2^(failures-1), maxBackoff) * (0.8 ~ 1.2)
// 예: 1회≈0.8~1.2s, 2회≈1.6~2.4s, 3회≈3.2~4.8s, ...
func (wsc *WSClient) calcBackoff(failures int) time.Duration {
	backoff := float64(wsInitialBackoff) * math.Pow(2, float64(failures-1))
	if backoff > float64(wsMaxBackoff) {
		backoff = float64(wsMaxBackoff)
	}

	// ±20% jitter 적용 (0.8 ~ 1.2 범위의 랜덤 승수)
	jitter := 0.8 + rand.Float64()*0.4
	backoff *= jitter

	return time.Duration(backoff)
}

// metricsLogger 는 주기적으로 WebSocket 연결 메트릭을 로그에 출력한다.
// [개선] 연결 상태를 모니터링하여 끊김 빈도, 연속 가동 시간 등을 추적한다.
// 문제 진단 시 이 로그를 통해 끊김 패턴을 파악할 수 있다.
//
// [레이스 컨디션 수정]
// 기존: m := &wsc.metrics 로 포인터를 받아 필드를 직접 읽음
//
//	→ Start() goroutine과 동기화 없이 동시 접근 발생 (Go race detector 감지 가능)
//
// 수정: snapshot() helper를 통해 RLock으로 time.Time 필드를 보호하고
//
//	atomic.Load()로 int64 카운터를 읽음
func (wsc *WSClient) metricsLogger(ctx context.Context) {
	ticker := time.NewTicker(metricsLogInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			// [수정] goroutine-safe 스냅샷 조회 (직접 필드 접근 → snapshot() 사용)
			totalConns, totalDisconns, connAt, _ := wsc.metrics.snapshot()
			if wsc.connected.Load() && !connAt.IsZero() {
				uptime := time.Since(connAt).Round(time.Second)
				logging.Info("[WS] 메트릭: 연결=%d회, 끊김=%d회, 현재 연속 가동=%s",
					totalConns, totalDisconns, uptime)
			} else {
				logging.Info("[WS] 메트릭: 연결=%d회, 끊김=%d회, 현재 상태=미연결",
					totalConns, totalDisconns)
			}
		case <-ctx.Done():
			return
		case <-wsc.done:
			return
		}
	}
}
