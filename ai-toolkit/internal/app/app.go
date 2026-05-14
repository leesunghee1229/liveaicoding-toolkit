package app

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"ai-mvp/ai-toolkit/internal/api"
	"ai-mvp/ai-toolkit/internal/config"
	"ai-mvp/ai-toolkit/internal/logging"
	"ai-mvp/ai-toolkit/internal/provider"
	"ai-mvp/ai-toolkit/internal/runner"
	"ai-mvp/ai-toolkit/internal/version"
	"ai-mvp/ai-toolkit/internal/wsclient"
)

// ─────────────────────────────────────────────────────
// main.go — AI Toolkit 엔트리포인트
// WebSocket(주 채널)으로 서버에서 실시간 티켓 이벤트를 수신하고,
// 60초 간격 폴링(폴백)으로 누락 방지를 보장한다.
// 각 티켓에 대해 AI CLI(Claude, Copilot, Codex)를 헤드리스 모드로 실행한다.
// --provider 플래그로 AI 프로바이더를 선택할 수 있다 (기본: claude).
// ─────────────────────────────────────────────────────

const (
	// 폴링 간격 (60초) — WebSocket이 주 채널이므로 폴링은 폴백 역할
	pollInterval = 60 * time.Second
	// 폴링 실패 시 첫 재시도 간격 — 성공 간격(60초)보다 짧게 두어
	// WebSocket 장애 시 폴링 폴백이 너무 늦어지지 않도록 한다.
	initialPollBackoff = 20 * time.Second
	// 연속 실패 시 최대 폴링 간격 — exponential backoff의 상한선 (5분)
	maxPollInterval = 5 * time.Minute
	// 최대 동시 실행 프로세스 수 — 시스템 리소스 고갈 방지
	maxConcurrentProcesses = 5
	// 최대 동시 계획 작성 프로세스 수 — 계획 작성은 구현보다 가벼워 10개까지 허용
	maxConcurrentPlanProcesses = 10
	// graceful shutdown 대기 타임아웃
	shutdownTimeout = 10 * time.Second
	// testCompletionDelay 는 ai-toolkit-test 운영 바이너리의 기본 완료 지연 시간이다.
	testCompletionDelay = 30 * time.Second
)

// RunOptions 는 ai-toolkit 실행 바이너리별 동작 차이를 주입한다.
// 기본 Run()은 빈 옵션으로 호출되어 기존 정상 바이너리 동작을 유지한다.
type RunOptions struct {
	TestMode            bool
	TestCompletionDelay time.Duration
}

func Run() {
	RunWithOptions(RunOptions{})
}

// RunTest 는 ai-toolkit-test 바이너리 전용 엔트리포인트다.
// Redis Pub/Sub/WebSocket/polling/pickup 흐름은 그대로 사용하되 실제 AI CLI 실행은 runner 테스트 모드가 대체한다.
func RunTest() {
	RunWithOptions(RunOptions{
		TestMode:            true,
		TestCompletionDelay: testCompletionDelay,
	})
}

func RunWithOptions(options RunOptions) {
	// 0. CLI 플래그 파싱 — --provider 옵션으로 AI CLI 도구를 선택한다
	//    기본값: "claude" (기존 동작 유지, 하위 호환성 보장)
	//    옵션: "copilot" (GitHub Copilot CLI), "codex" (OpenAI Codex CLI)
	flagSet := flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	providerFlag := flagSet.String("provider", provider.ProviderClaude,
		fmt.Sprintf(
			"AI 프로바이더 선택 (%s, %s, %s 중 하나, 기본: %s)",
			provider.ProviderClaude,
			provider.ProviderCopilot,
			provider.ProviderCodex,
			provider.ProviderClaude,
		))
	flagSet.Parse(os.Args[1:])

	logging.Info("========================================")
	if options.TestMode {
		logging.Info("AI Toolkit 테스트 모드 시작")
	} else {
		logging.Info("AI Toolkit 시작")
	}
	logging.Info("========================================")

	// 0-1. 프로바이더 유효성 검증 및 인스턴스 생성
	aiProvider, ok := provider.NewAIProvider(*providerFlag)
	if !ok {
		logging.Error(
			"지원하지 않는 프로바이더: '%s' (지원: %s, %s, %s)",
			*providerFlag,
			provider.ProviderClaude,
			provider.ProviderCopilot,
			provider.ProviderCodex,
		)
		os.Exit(1)
	}
	logging.Info("AI 프로바이더: %s", aiProvider.Name())

	// 1. 설정 파일 로드
	appConfig, err := config.Load()
	if err != nil {
		logging.Error("설정 로드 실패: %v", err)
		os.Exit(1)
	}
	// CLI 플래그의 프로바이더 설정을 config에 반영
	appConfig.Provider = aiProvider.Name()
	logging.Info("설정 로드 완료: API URL = %s", appConfig.APIURL)
	logging.Info("프로젝트 루트: %s", appConfig.ProjectRoot)
	if options.TestMode {
		if appConfig.MCPURL == "" {
			logging.Error("테스트 모드는 MCP URL이 필요합니다: .ai-toolkit.json mcpUrl 또는 .mcp.json works-ticket.url을 설정하세요")
			os.Exit(1)
		}
		logging.Info("테스트 모드 MCP URL 설정 완료")
	}
	if appConfig.Identifier != "" {
		logging.Info("AI 워커 식별자 설정 감지: %s (현재 실행 라우팅에는 사용하지 않음)", appConfig.Identifier)
	}
	if appConfig.ProjectKey != "" {
		logging.Info("프로젝트 필터 활성화: projectKey='%s' (ticketKey prefix '%s_'만 처리)", appConfig.ProjectKey, appConfig.ProjectKey)
	}

	// 2. 버전 호환성 체크 — 서버가 요구하는 ai-toolkit 버전과 현재 버전을 비교한다.
	//    버전이 맞지 않으면 명확한 오류 메시지를 출력하고 즉시 종료한다.
	//    이 체크는 WebSocket 연결 및 폴링 루프 시작 전에 수행된다.
	logging.Info("버전 체크 중... (현재 버전: %s)", version.Version)
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer checkCancel()
	if err := checkVersionCompatibility(checkCtx, appConfig); err != nil {
		logging.Error("%v", err)
		os.Exit(1)
	}
	logging.Info("버전 체크 통과: %s", version.Version)

	// 3. 프로세스 매니저 초기화 (최대 동시 실행 수 제한 포함)
	pm := runner.NewProcessManagerWithOptions(appConfig.ProjectRoot, maxConcurrentProcesses, appConfig, aiProvider, runner.TestModeOptions{
		Enabled:         options.TestMode,
		CompletionDelay: options.TestCompletionDelay,
	})
	logging.Info("최대 동시 실행 프로세스: %d", maxConcurrentProcesses)
	logging.Info("최대 동시 계획 작성 프로세스: %d", maxConcurrentPlanProcesses)
	if options.TestMode {
		logging.Info("테스트 모드 완료 지연: %s", options.TestCompletionDelay)
	}

	// 4. 전역 context 설정
	//    cancel() 호출 시 진행 중인 HTTP 요청 및 WebSocket 연결도 즉시 취소된다
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 5. OS 시그널 채널 설정 (Ctrl+C, kill 등)
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	// 6. WebSocket 클라이언트 시작 — 서버의 /agent-ws에 연결하여 실시간 이벤트 수신
	wsc := wsclient.NewWSClient(appConfig)
	go wsc.Start(ctx)
	defer wsc.Close()
	logging.Info("WebSocket 클라이언트 시작: %s", appConfig.WebSocketURL())

	// 7. one-shot poll timer 생성 — backoff 스케줄을 관리한다.
	// ticker와 달리 매 사이클마다 다음 폴링 시각을 정확히 재설정할 수 있고,
	// 무엇보다 backoff 대기 때문에 메인 select 루프를 block하지 않는다.
	pollTimer := time.NewTimer(pollInterval)
	defer stopTimer(pollTimer)

	logging.Info("폴링 시작 (간격: %s, WebSocket 폴백)", pollInterval)
	logging.Info("종료하려면 Ctrl+C 를 누르세요")
	logging.Info("----------------------------------------")

	// 연속 실패 카운터 — API 에러가 반복되면 exponential backoff 적용
	consecutiveFailures := 0

	// 시작 즉시 첫 폴링 실행 후 다음 poll timer를 예약한다.
	consecutiveFailures = runPollCycle(ctx, appConfig, pm, pollTimer, consecutiveFailures)

	// 7. 메인 이벤트 루프 — WebSocket(실시간) + 폴링(60초 폴백) 이중 채널
	//    [개선] 재연결/subscriber 상태 채널 추가로 이벤트 유실 구간 최소화
	//    [수정] 루프 시작 시 TicketCh를 우선 비차단 확인하여
	//    이미 버퍼에 들어온 WebSocket 티켓이 polling보다 앞서 실행되도록 보장한다.
	for {
		select {
		case ticket := <-wsc.TicketCh():
			logging.Info("[WS] 티켓 처리 시작: %s", ticket.TicketKey)
			if err := pm.RunTicket(ctx, ticket); err != nil {
				logging.Error("[WS] 프로세스 실행 실패 (ticketKey='%s'): %v", ticket.TicketKey, err)
			}
			continue
		default:
			// 우선 처리할 buffered WS 티켓이 없으면 일반 이벤트 select로 진행
		}

		select {
		case ticket := <-wsc.TicketCh():
			// [실시간] WebSocket으로 수신된 티켓 즉시 처리
			logging.Info("[WS] 티켓 처리 시작: %s", ticket.TicketKey)
			if err := pm.RunTicket(ctx, ticket); err != nil {
				logging.Error("[WS] 프로세스 실행 실패 (ticketKey='%s'): %v", ticket.TicketKey, err)
			}

		case <-wsc.ReconnectedCh():
			// [개선] WebSocket 재연결 성공 → 즉시 폴링으로 놓친 이벤트 보상
			// 끊겨 있는 동안 Redis Pub/Sub로 발행된 이벤트는 유실되므로,
			// 재연결 직후 API를 폴링하여 대기 중인 티켓을 즉시 확인한다.
			logging.Info("[WS] 재연결 감지 — 즉시 폴링으로 놓친 이벤트 보상")
			consecutiveFailures = runPollCycle(ctx, appConfig, pm, pollTimer, consecutiveFailures)

		case status := <-wsc.SubscriberCh():
			// [개선] Redis subscriber 상태 알림 처리
			// 서버의 Redis subscriber가 끊기면 WebSocket은 살아있지만
			// 티켓 이벤트가 전달되지 않는 "좀비 연결" 상태가 된다.
			// 이 경우 즉시 폴링으로 폴백하여 이벤트 누락을 방지한다.
			if status == "reconnecting" || status == "disconnected" {
				logging.Info("[WS] Redis subscriber %s — 즉시 폴링 폴백", status)
				consecutiveFailures = runPollCycle(ctx, appConfig, pm, pollTimer, consecutiveFailures)
			} else {
				logging.Info("[WS] Redis subscriber 상태: %s", status)
			}

		case <-pollTimer.C:
			// [수정] backoff는 timer 스케줄로만 표현한다.
			// 여기서는 이미 "지금이 다음 polling 시각"이라는 뜻이므로 즉시 pollAndRun을 실행한다.
			consecutiveFailures = runPollCycle(ctx, appConfig, pm, pollTimer, consecutiveFailures)

		case sig := <-sigChan:
			doShutdown(sig, pm, cancel)
			return
		}
	}
}

// runPollCycle 은 하나의 polling 사이클을 실행하고 다음 polling 시각을 예약한다.
//
// 핵심 규칙:
//   - polling 실패 backoff는 "다음 poll 시각"만 늦춘다
//   - 메인 이벤트 루프 자체를 sleep으로 막지 않는다
//   - 따라서 WebSocket ticketCh는 backoff 중에도 즉시 소비된다
func runPollCycle(
	ctx context.Context,
	appConfig *config.AppConfig,
	pm *runner.ProcessManager,
	pollTimer *time.Timer,
	consecutiveFailures int,
) int {
	if pollAndRun(ctx, appConfig, pm) {
		resetTimer(pollTimer, pollInterval)
		return 0
	}

	nextFailures := consecutiveFailures + 1
	backoff := calcBackoff(nextFailures)
	logging.Info("연속 %d회 실패, 다음 폴링까지 %s 대기", nextFailures, backoff)
	resetTimer(pollTimer, backoff)
	return nextFailures
}

// resetTimer 는 one-shot timer를 안전하게 재설정한다.
//
// time.Timer는 이미 발화했거나 대기 중일 수 있으므로 Stop() 후 채널을 drain한 뒤
// Reset()해야 stale 신호 때문에 즉시 깨어나는 버그를 막을 수 있다.
func resetTimer(timer *time.Timer, delay time.Duration) {
	if delay < 0 {
		delay = 0
	}

	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(delay)
}

// stopTimer 는 defer에서 사용하는 안전한 timer 종료 헬퍼이다.
func stopTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

// doShutdown 은 종료 시그널 수신 시 graceful shutdown을 수행한다.
// [개선] 기존 time.Sleep(2초) → WaitGroup 기반 Shutdown(timeout)으로 변경
func doShutdown(sig os.Signal, pm *runner.ProcessManager, cancel context.CancelFunc) {
	logging.Info("========================================")
	logging.Info("종료 시그널 수신: %v", sig)

	// 진행 중인 HTTP 요청 즉시 취소 (context 기반)
	cancel()

	// 실행 중인 프로세스 정리 — WaitGroup 기반으로 모든 goroutine 완료 대기
	runningCount := pm.RunningCount()
	if runningCount > 0 {
		logging.Info("실행 중인 프로세스 %d개 종료 중...", runningCount)
		pm.Shutdown(shutdownTimeout)
	}

	logging.Info("AI Toolkit 종료")
	logging.Info("========================================")
}

// calcBackoff 는 연속 실패 횟수에 따른 polling retry 지연 시간을 계산한다.
// 공식: min(initialPollBackoff * 2^(failures-1), maxPollInterval)
// 예: 1회=20s, 2회=40s, 3회=80s, 4회=160s, 5회+=300s(max)
func calcBackoff(failures int) time.Duration {
	if failures <= 0 {
		return initialPollBackoff
	}

	backoff := initialPollBackoff
	for i := 1; i < failures && backoff < maxPollInterval; i++ {
		backoff *= 2
	}
	if backoff > maxPollInterval {
		backoff = maxPollInterval
	}
	return backoff
}

// pollAndRun 은 한 번의 폴링 사이클을 실행한다.
// API를 호출하여 대기 티켓을 조회하고, 각 티켓에 대해 AI CLI 프로세스를 실행한다.
// 성공 시 true, 핵심 RUN/PLAN API 호출 실패 시 false를 반환한다 (backoff 판단에 사용).
// 코드 리뷰 조회는 부가 경로이므로 실패해도 기존 RUN/PLAN 실행을 막지 않는다.
func pollAndRun(ctx context.Context, appConfig *config.AppConfig, pm *runner.ProcessManager) bool {
	// 실행 중인 프로세스 상태 로깅
	runningIds := pm.RunningProcessKeys()
	if len(runningIds) > 0 {
		logging.Info("현재 실행 중: [%s]", strings.Join(runningIds, ", "))
	}

	// API 호출하여 RUN/PLAN 대기 티켓 조회 (context 전달 — 종료 시 즉시 취소)
	tickets, err := api.FetchRunningTickets(ctx, appConfig)
	if err != nil {
		logging.Error("티켓 조회 실패: %v", err)
		return false
	}
	planningTickets, err := api.FetchPlanningTickets(ctx, appConfig)
	if err != nil {
		logging.Error("계획 작성 티켓 조회 실패: %v", err)
		return false
	}
	tickets = append(tickets, planningTickets...)
	codeReviewTickets, err := api.FetchCodeReviewTickets(ctx, appConfig)
	if err != nil {
		logging.Error("코드 리뷰 티켓 조회 실패: %v", err)
	} else {
		tickets = append(tickets, codeReviewTickets...)
	}

	// 대기 티켓이 없는 경우
	if len(tickets) == 0 {
		logging.Debug("대기 중인 티켓 없음")
		return true
	}

	logging.Info("대기 티켓 %d건 발견", len(tickets))

	// 각 티켓에 대해 프로세스 실행 시도
	for _, ticket := range tickets {
		// 이미 실행 중인 identifier는 RunTicket 내부에서 스킵 처리
		if err := pm.RunTicket(ctx, ticket); err != nil {
			logging.Error("프로세스 실행 실패 (ticketKey='%s'): %v", ticket.TicketKey, err)
		}
	}

	return true
}

// checkVersionCompatibility 는 서버에서 현재 요구하는 ai-toolkit 버전을 조회하고
// 현재 클라이언트 버전과 비교하여 호환성을 검증한다.
//
// 버전이 일치하지 않으면 사용자에게 명확한 오류 메시지를 포함한 error를 반환한다.
// 호출 측(Run())에서 이 에러를 받으면 os.Exit(1)로 즉시 종료한다.
//
// 버전 비교 방식: exact match (정확히 일치해야 함)
// → semver 비교가 아닌 단순 문자열 비교를 사용하여
//
//	클라이언트와 서버가 동일한 버전임을 보장한다.
func checkVersionCompatibility(ctx context.Context, appConfig *config.AppConfig) error {
	configInfo, err := api.FetchConfigInfo(ctx, appConfig)
	if err != nil {
		// 서버에 연결할 수 없거나 인증에 실패한 경우
		return fmt.Errorf("서버 버전 정보 조회 실패: %w", err)
	}

	serverRequiredVersion := configInfo.Version
	clientVersion := version.Version

	// 버전이 정확히 일치하면 통과
	if clientVersion == serverRequiredVersion {
		return nil
	}

	// 버전 불일치 — 명확한 안내 메시지 반환
	return fmt.Errorf(
		"\n========================================\n"+
			"❌ ai-toolkit 버전이 서버와 맞지 않습니다!\n"+
			"   현재 버전:      %s\n"+
			"   서버 요구 버전: %s\n"+
			"최신 버전의 ai-toolkit으로 업데이트 후 다시 실행해주세요.\n"+
			"========================================",
		clientVersion,
		serverRequiredVersion,
	)
}
