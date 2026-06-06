package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ai-mvp/ai-toolkit/internal/api"
	"ai-mvp/ai-toolkit/internal/config"
	"ai-mvp/ai-toolkit/internal/logger"
	"ai-mvp/ai-toolkit/internal/logging"
	"ai-mvp/ai-toolkit/internal/mcpclient"
	"ai-mvp/ai-toolkit/internal/model"
	"ai-mvp/ai-toolkit/internal/provider"
)

// ─────────────────────────────────────────────────────
// runner.go — AI CLI 프로세스 실행 및 ticketKey별 동시성 관리
// Claude CLI, Copilot CLI, Codex CLI를 provider.AIProvider 인터페이스를 통해 실행한다.
// ─────────────────────────────────────────────────────

const (
	// 동시 실행 가능한 최대 구현(RUN) AI CLI 프로세스 수 (기본값)
	defaultMaxConcurrent = 5
	// 동시 실행 가능한 최대 계획 작성 AI CLI 프로세스 수 (기본값)
	defaultMaxPlanConcurrent = 10
	// defaultTestCompletionDelay 는 ai-toolkit-test 운영 바이너리의 완료 지연 시간이다.
	defaultTestCompletionDelay = 30 * time.Second
)

// TestModeOptions 는 ai-toolkit-test 바이너리에서 AI CLI 대신 테스트 완료 처리를 수행하기 위한 옵션이다.
type TestModeOptions struct {
	Enabled         bool
	CompletionDelay time.Duration
}

// ProcessManager 는 ticketKey별로 AI CLI 프로세스를 추적하고
// 같은 ticketKey의 중복 실행을 방지한다.
type ProcessManager struct {
	mu                 sync.Mutex           // 동시 접근 보호
	wg                 sync.WaitGroup       // goroutine 완료 추적 — graceful shutdown 시 WaitGroup.Wait()로 대기
	running            map[string]*exec.Cmd // processKey → 실행 중인 프로세스
	runningIdentifiers map[string]string    // identifier → processKey, 같은 AI 워커 중복 실행 방지
	projectRoot        string               // AI CLI 프로세스를 실행할 작업 디렉토리 (프로젝트 루트)
	maxConcurrent      int                  // 최대 동시 실행 프로세스 수
	semaphore          chan struct{}        // 동시 실행 수 제한용 세마포어 (buffered channel)
	maxPlanConcurrent  int                  // 계획 작성 최대 동시 실행 프로세스 수
	planSemaphore      chan struct{}        // 계획 작성 동시 실행 수 제한용 세마포어
	config             *config.AppConfig    // API 설정 — 프로세스 시작 후 pickup API 호출에 사용
	provider           provider.AIProvider  // AI CLI 프로바이더 (Claude, Copilot, Codex)
	testMode           TestModeOptions      // 테스트 실행 모드 설정 — AI CLI 실행을 건너뛰고 MCP/API 완료만 수행
	mcpClient          *mcpclient.Client    // 테스트 모드에서 MCP tools/call을 직접 호출하는 클라이언트
}

// NewProcessManager 는 새로운 ProcessManager를 생성한다.
// projectRoot: AI CLI 프로세스가 실행될 작업 디렉토리 (프로젝트 루트 절대 경로).
// maxConcurrent: 동시에 실행할 수 있는 최대 프로세스 수 (0 이하이면 기본값 5 사용).
// config: API 설정 (pickup API 호출용).
// provider: AI CLI 프로바이더 (Claude, Copilot, Codex).
func NewProcessManager(projectRoot string, maxConcurrent int, config *config.AppConfig, provider provider.AIProvider) *ProcessManager {
	return NewProcessManagerWithOptions(projectRoot, maxConcurrent, config, provider, TestModeOptions{})
}

// NewProcessManagerWithOptions 는 테스트 모드 같은 실행 옵션을 주입할 수 있는 생성자다.
// 기존 NewProcessManager는 이 함수를 기본 옵션으로 호출하므로 정상 바이너리 동작은 유지된다.
func NewProcessManagerWithOptions(
	projectRoot string,
	maxConcurrent int,
	config *config.AppConfig,
	provider provider.AIProvider,
	testMode TestModeOptions,
) *ProcessManager {
	if maxConcurrent <= 0 {
		maxConcurrent = defaultMaxConcurrent
	}
	if testMode.Enabled && testMode.CompletionDelay <= 0 {
		testMode.CompletionDelay = defaultTestCompletionDelay
	}
	return &ProcessManager{
		running:            make(map[string]*exec.Cmd),
		runningIdentifiers: make(map[string]string),
		projectRoot:        projectRoot,
		maxConcurrent:      maxConcurrent,
		semaphore:          make(chan struct{}, maxConcurrent),
		maxPlanConcurrent:  defaultMaxPlanConcurrent,
		planSemaphore:      make(chan struct{}, defaultMaxPlanConcurrent),
		config:             config,
		provider:           provider,
		testMode:           testMode,
		mcpClient:          mcpclient.New(),
	}
}

// IsRunning 은 해당 processKey의 프로세스가 실행 중인지 확인한다.
func (pm *ProcessManager) IsRunning(processKey string) bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	_, exists := pm.running[processKey]
	return exists
}

// processKeyFor 는 RUN/PLAN/REVIEW 프로세스를 같은 ticketKey라도 독립적으로 추적하기 위한 키를 만든다.
func processKeyFor(ticket model.RunningTicket) string {
	if model.IsPlanTicketMode(ticket.Mode) {
		return "plan:" + ticket.TicketKey
	}
	if model.IsReviewTicketMode(ticket.Mode) {
		return "review:" + ticket.TicketKey
	}
	return "ticket:" + ticket.TicketKey
}

// acquireSlot 은 실행 모드별 세마포어를 non-blocking으로 획득한다.
func (pm *ProcessManager) acquireSlot(mode string, processKey string) bool {
	if model.IsCommentResultMode(mode) {
		select {
		case pm.planSemaphore <- struct{}{}:
			return true
		default:
			logging.Info("스킵: 최대 댓글형 작업 동시 실행 수(%d)에 도달하여 '%s' 실행을 보류합니다",
				pm.maxPlanConcurrent, processKey)
			return false
		}
	}

	select {
	case pm.semaphore <- struct{}{}:
		return true
	default:
		logging.Info("스킵: 최대 동시 실행 수(%d)에 도달하여 '%s' 실행을 보류합니다",
			pm.maxConcurrent, processKey)
		return false
	}
}

// releaseSlot 은 acquireSlot에서 획득한 실행 모드별 세마포어를 반환한다.
func (pm *ProcessManager) releaseSlot(mode string) {
	if model.IsCommentResultMode(mode) {
		<-pm.planSemaphore
		return
	}
	<-pm.semaphore
}

// pickupByMode 는 RUN/PLAN/REVIEW 모드별 선점 API를 호출한다.
func (pm *ProcessManager) pickupByMode(ctx context.Context, ticket model.RunningTicket) (model.PickupResult, error) {
	if model.IsPlanTicketMode(ticket.Mode) {
		return api.PickupPlanTicket(ctx, pm.config, ticket.TicketKey)
	}
	if model.IsReviewTicketMode(ticket.Mode) {
		return api.PickupCodeReviewTicket(ctx, pm.config, ticket.TicketKey)
	}
	return api.PickupTicket(ctx, pm.config, ticket.TicketKey)
}

// RunTicket 은 티켓에 대해 AI CLI 프로세스를 실행한다 (Claude, Copilot, Codex).
// 이미 같은 ticketKey의 프로세스가 실행 중이면 스킵한다.
// 동시 실행 수가 maxConcurrent에 도달하면 스킵한다 (다음 폴링 사이클에서 재시도).
// 프로세스는 goroutine에서 비동기로 실행되며, 완료 시 자동으로 정리된다.
//
// ctx는 pickup API 호출 시 사용되며, 프로세스 시작 직후 백엔드에
// 상태를 in_progress로 변경 요청한다 (상태 갭 해소).
//
// [기존 대비 개선 사항]
// 1. cmd.Start() + cmd.Wait() 분리로 cmd.Process race condition 해결
// 2. semaphore(buffered channel)로 최대 동시 실행 수 제한
// 3. stdout/stderr를 로그 파일로 캡처하여 디버깅 가능
// 4. sync.WaitGroup으로 goroutine 완료 추적
// 5. 프로세스 시작 직후 pickup API 호출로 상태 갭 해소
// 6. provider.AIProvider 인터페이스를 통해 Claude/Copilot/Codex 간 전환 지원
func (pm *ProcessManager) RunTicket(ctx context.Context, ticket model.RunningTicket) error {
	ticket.Mode = model.NormalizeTicketMode(ticket.Mode)
	processKey := processKeyFor(ticket)
	identifier := strings.TrimSpace(ticket.Identifier)
	if identifier == "" {
		message := "서버가 전달한 AI 워커 identifier가 비어 있어 실행할 수 없습니다"
		logging.Error("스킵: ticketKey='%s' mode='%s' — %s", ticket.TicketKey, ticket.Mode, message)
		reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer reportCancel()
		api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error", message)
		return nil
	}

	if !pm.acquireSlot(ticket.Mode, processKey) {
		return nil
	}

	identifierReserved := false
	releaseIdentifier := func() {
		if !identifierReserved {
			return
		}
		pm.mu.Lock()
		if pm.runningIdentifiers[identifier] == processKey {
			delete(pm.runningIdentifiers, identifier)
		}
		pm.mu.Unlock()
		identifierReserved = false
	}

	pm.mu.Lock()
	// 이미 실행 중인 ticketKey인 경우 스킵
	if _, exists := pm.running[processKey]; exists {
		pm.mu.Unlock()
		pm.releaseSlot(ticket.Mode)
		logging.Info("스킵: '%s' 티켓이 이미 실행 중입니다", processKey)
		return nil
	}
	if existingProcessKey, exists := pm.runningIdentifiers[identifier]; exists {
		pm.mu.Unlock()
		pm.releaseSlot(ticket.Mode)
		logging.Info(
			"스킵: identifier='%s' 는 이미 '%s' 작업을 실행 중입니다",
			identifier,
			existingProcessKey,
		)
		return nil
	}
	pm.runningIdentifiers[identifier] = processKey
	identifierReserved = true
	// 첫 번째 중복 확인 후 즉시 락 해제 — 이후 setup/HTTP 작업은 락 없이 수행
	// (뮤텍스를 HTTP 호출 동안 잡아두면 다른 goroutine의 모든 티켓 처리가 최대 10초 차단됨)
	pm.mu.Unlock()

	// ai-toolkit-test 모드는 pickup 성공 뒤 실제 AI CLI를 실행하지 않고,
	// 지정된 지연 후 MCP 도구와 backend 완료 API만 호출한다.
	if pm.testMode.Enabled {
		return pm.runTestTicket(ctx, ticket, processKey, identifier, releaseIdentifier)
	}

	// AI CLI 프롬프트 구성 — .ai-toolkit.json의 promptTemplate 우선, 없으면 기본 프롬프트 사용
	// 에이전트에게 작업 완료 후 반드시 complete_ticket 도구를 호출하도록 명시한다.
	// complete_ticket을 호출하지 않으면 티켓이 in_progress에 영구 정체되므로,
	// 프롬프트에서 명확히 지시하여 에이전트가 올바르게 워크플로를 완료하도록 한다.
	prompt := pm.buildPrompt(ticket)

	// AI 프로바이더를 통해 CLI 명령 구성 (Claude, Copilot, Codex)
	// ticket.AiModel, ticket.AiEffort는 Run 실행 시 선택된 값 — 빈 문자열이면 CLI 기본값 사용
	cmd := pm.provider.BuildCommand(
		prompt,
		pm.projectRoot,
		pm.config.MCPConfigPath,
		model.NormalizeTicketMode(ticket.Mode),
		ticket.AiModel,
		ticket.AiEffort,
	)

	// 실행될 CLI 명령어와 옵션들을 로깅
	logging.Info("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	logging.Info("📋 CLI 명령어 구성 (ticketKey='%s')", ticket.TicketKey)
	logging.Info("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	logging.Info("🤖 프로바이더: %s", pm.provider.Name())
	logging.Info("🧭 실행 모드: %s", ticket.Mode)
	logging.Info("📁 작업 디렉토리: %s", cmd.Dir)
	logging.Info("💻 명령어: %s", cmd.Path)
	logging.Info("⚙️  옵션:")
	for i, arg := range cmd.Args[1:] {
		logging.Debug("   [%d] %s", i+1, redactSensitiveCLIArg(arg))
	}
	if ticket.AiModel != "" {
		logging.Debug("   🎯 모델: %s", ticket.AiModel)
	}
	if ticket.AiEffort != "" {
		logging.Debug("   ⚡ 노력 레벨: %s", ticket.AiEffort)
	}
	if pm.config.MCPConfigPath != "" {
		logging.Debug("   🔌 MCP 설정: %s", pm.config.MCPConfigPath)
	}
	logging.Info("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	// stdout/stderr 로그 파일 설정 — AI CLI 프로세스의 출력을 파일로 기록하여 디버깅 가능
	logFile, err := pm.createLogFile(processKey)
	if err != nil {
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		return fmt.Errorf("로그 파일 생성 실패: %w", err)
	}

	// StreamLogger 생성 — AI CLI의 스트림 출력을 실시간 파싱하고 주요 이벤트를 콘솔에 출력
	// providerName을 전달하여 로그 헤더와 파싱 방식을 프로바이더에 맞게 조정
	streamLogger := logger.NewStreamLogger(ticket.TicketKey, logFile, pm.provider.Name(), pm.provider.SupportsStreamParsing())
	streamLogger.WriteLogHeader(prompt)

	// stdout/stderr를 하나의 파싱 스트림으로 합친다.
	// 일부 CLI는 JSONL 이벤트를 stderr로 내보낼 수 있으므로 stderr를 로그 파일에만 쓰면
	// complete_ticket 같은 필수 MCP 성공 이벤트를 후처리 검증에서 놓칠 수 있다.
	streamReader, streamWriter := io.Pipe()
	cmd.Stdout = streamWriter
	cmd.Stderr = streamWriter

	// ─── 핵심 변경: cmd.Start() 전에 픽업 선점 ────────────────────────────────
	//
	// 같은 프로젝트에 여러 ai-toolkit 인스턴스가 동시에 같은 이벤트를 수신하면
	// 모두 이 지점에 도달한다. api.PickupTicket을 먼저 호출하여 백엔드에서 원자적으로
	// 선점한 후, claimed=true인 인스턴스만 AI 프로세스를 시작한다.
	//
	// 백엔드는 PostgreSQL UPDATE WHERE status IN ('open','backlog')로 행 레벨 잠금을
	// 사용하므로 동시 호출 시 정확히 하나의 인스턴스만 claimed=true를 받는다.
	//
	// 뮤텍스(pm.mu)를 잡지 않은 상태에서 HTTP 호출을 수행한다.
	// (뮤텍스를 10초 타임아웃 HTTP 호출 동안 잡으면 다른 모든 티켓 처리가 차단됨)
	// 부모 ctx 대신 독립 context 사용 — 셧다운 시에도 pickup 완료 보장
	pickupCtx, pickupCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer pickupCancel()
	pickupResult, pickupErr := pm.pickupByMode(pickupCtx, ticket)
	if pickupErr != nil {
		streamReader.Close()
		streamWriter.Close()
		logFile.Close()
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		// 픽업 API 호출 자체가 실패한 경우 — 백엔드에 오류 이벤트 보고
		go func() {
			reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer reportCancel()
			api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error",
				"픽업 API 호출 실패: "+pickupErr.Error())
		}()
		return fmt.Errorf("티켓 pickup 실패 (ticketKey='%s'): %w", ticket.TicketKey, pickupErr)
	}
	if !pickupResult.Claimed {
		streamReader.Close()
		streamWriter.Close()
		logFile.Close()
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		switch pickupResult.Reason {
		case model.PickupReasonIdentifierBusy:
			logging.Info(
				"보류: ticketKey='%s' identifier='%s' 는 이미 다른 작업을 실행 중입니다",
				ticket.TicketKey,
				ticket.Identifier,
			)
		case model.PickupReasonNotRunnable:
			logging.Info("스킵: '%s' 티켓은 더 이상 실행 조건을 충족하지 않습니다", ticket.TicketKey)
		default:
			logging.Info("스킵: '%s' 티켓을 다른 인스턴스가 이미 선점했습니다", ticket.TicketKey)
			// 건너뜀 이벤트를 백엔드에 보고 — 프론트엔드에 토스트로 표시
			go func() {
				reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer reportCancel()
				api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "skip",
					"다른 에이전트 인스턴스가 이미 이 티켓을 선점했습니다")
			}()
		}
		return nil
	}
	if model.IsPlanTicketMode(ticket.Mode) {
		logging.Info("계획 작성 선점 성공: ticketKey='%s' → plan_ticket=processing", ticket.TicketKey)
	} else if model.IsReviewTicketMode(ticket.Mode) {
		logging.Info("코드 리뷰 선점 성공: ticketKey='%s' → code_review_ticket=processing", ticket.TicketKey)
	} else {
		logging.Info("티켓 선점 성공: ticketKey='%s' → status=in_progress", ticket.TicketKey)
	}
	// ──────────────────────────────────────────────────────────────────────────

	// 선점 성공 후 뮤텍스 재획득 + processKey 이중 확인
	// (pickup HTTP 호출 중 동일 ticketKey가 다른 경로로 등록됐을 가능성 방어)
	pm.mu.Lock()
	if _, exists := pm.running[processKey]; exists {
		pm.mu.Unlock()
		streamReader.Close()
		streamWriter.Close()
		logFile.Close()
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		logging.Info("스킵: pickup 후 '%s' 티켓이 이미 등록됐습니다", processKey)
		return nil
	}

	// cmd.Start()로 프로세스를 먼저 시작하여 cmd.Process를 초기화한다.
	// [수정 이유] 기존 cmd.Run()은 goroutine 안에서 호출되어 Start 전에
	// StopAll()이 cmd.Process를 읽으면 race condition이 발생했음.
	// Start()로 분리하면 맵에 등록하기 전에 Process가 확실히 초기화된다.
	if err := cmd.Start(); err != nil {
		streamReader.Close()
		streamWriter.Close()
		logFile.Close()
		pm.mu.Unlock()
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		if model.IsCommentResultMode(ticket.Mode) {
			pm.cleanupFailedCommentOnlyTicket(ticket, err)
		}
		// 프로세스 시작 실패 — 백엔드에 오류 이벤트 보고
		go func() {
			reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer reportCancel()
			api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error",
				"AI 프로세스 시작 실패: "+err.Error())
		}()
		return fmt.Errorf("프로세스 시작 실패 (ticketKey='%s'): %w", ticket.TicketKey, err)
	}

	// 프로세스 맵에 등록 (Start 성공 후이므로 cmd.Process가 반드시 non-nil)
	pm.running[processKey] = cmd
	pm.mu.Unlock()

	logging.Info("실행 시작: ticketKey='%s'", ticket.TicketKey)
	logging.Info("프롬프트: %s", prompt)
	logging.Info("로그 파일: %s", logFile.Name())

	// goroutine에서 프로세스 완료를 대기하고 자원을 정리한다
	pm.wg.Add(1)
	go func() {
		defer pm.wg.Done()                // WaitGroup 카운터 감소 — Shutdown()이 완료를 감지
		defer logFile.Close()             // 로그 파일 핸들 해제
		defer pm.releaseSlot(ticket.Mode) // 세마포어 반환 — 다른 프로세스가 슬롯을 사용 가능

		streamDone := make(chan struct{})
		go func() {
			defer close(streamDone)
			// stdout과 stderr를 통합한 JSONL 스트림을 실시간 파싱한다.
			// ProcessStream은 streamWriter가 닫혀 EOF가 전달될 때까지 블로킹한다.
			streamLogger.ProcessStream(streamReader)
		}()

		processErr := cmd.Wait()
		streamWriter.Close()
		<-streamDone
		validationErr := error(nil)

		// 프로세스 완료 대기 (cmd.Start() 이후이므로 Wait()만 호출)
		if processErr != nil {
			streamLogger.MarkProcessExitError(processErr)
			logging.Error("프로세스 종료 (ticketKey='%s'): %v", ticket.TicketKey, processErr)
			// AI 프로세스가 오류 상태로 종료됨 — 백엔드에 오류 이벤트 보고
			reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer reportCancel()
			api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error",
				"AI 프로세스가 오류 상태로 종료됐습니다: "+processErr.Error())
			if model.IsCommentResultMode(ticket.Mode) {
				pm.cleanupFailedCommentOnlyTicket(ticket, processErr)
			}
		} else {
			validationErr = streamLogger.ValidateCompletion(ticket.Mode)
			if validationErr != nil {
				// run 모드 한정: complete_ticket 미호출 시 즉시 에러를 보고하지 않고
				// 최대 5회까지 천천히 재시도한다.
				// AI가 마지막 텍스트로 남긴 내용을 complete_ticket body로 사용해서
				// 루프 기능이 그냥 멈추는 상황을 방지한다.
				if ticket.Mode == model.TicketModeRun {
					validationErr = pm.retryCompleteTicket(ticket, streamLogger.LastTextContent(), validationErr)
				}

				if validationErr != nil {
					streamLogger.MarkValidationError(validationErr.Error())
					logging.Error(
						"프로세스 후처리 검증 실패 (ticketKey='%s', mode='%s'): %v",
						ticket.TicketKey,
						ticket.Mode,
						validationErr,
					)
					reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer reportCancel()
					api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error",
						validationErr.Error())
					if model.IsCommentResultMode(ticket.Mode) {
						pm.cleanupFailedCommentOnlyTicket(ticket, validationErr)
					}
				}
			}
			if validationErr == nil {
				streamLogger.MarkSuccessfulCompletion()
				logging.Info("프로세스 완료: ticketKey='%s'", ticket.TicketKey)
				if model.IsCommentResultMode(ticket.Mode) {
					completeCtx, completeCancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer completeCancel()
					if err := pm.completeCommentOnlyTicket(completeCtx, ticket); err != nil {
						logging.Error("댓글형 작업 완료 보고 실패 (ticketKey='%s', mode='%s'): %v", ticket.TicketKey, ticket.Mode, err)
						reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer reportCancel()
						api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error",
							"댓글형 작업 완료 보고 실패: "+err.Error())
					} else {
						logging.Info("댓글형 작업 완료 보고 성공: ticketKey='%s' mode='%s'", ticket.TicketKey, ticket.Mode)
					}
				}
			}
		}

		streamLogger.LogSummary()

		if ticket.Mode == model.TicketModeRun {
			releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer releaseCancel()
			if err := api.ReleaseRunTicketLock(releaseCtx, pm.config, ticket.TicketKey); err != nil {
				logging.Error("run 실행 락 해제 실패 (ticketKey='%s'): %v", ticket.TicketKey, err)
			} else {
				logging.Info("run 실행 락 해제 성공: ticketKey='%s'", ticket.TicketKey)
			}
		}

		// 완료 후 맵에서 제거
		pm.mu.Lock()
		delete(pm.running, processKey)
		if pm.runningIdentifiers[identifier] == processKey {
			delete(pm.runningIdentifiers, identifier)
		}
		pm.mu.Unlock()
	}()

	return nil
}

// runTestTicket 은 ai-toolkit-test 전용 실행 경로다.
//
// 정상 ai-toolkit과 동일하게 pickup API로 일감을 선점하지만, 실제 AI CLI 프로세스는 만들지 않는다.
// 대신 running 맵에 nil marker를 등록하여 로컬 중복 실행을 막고, 지연 시간이 지난 뒤
// MCP 도구 호출 → backend 완료 API 순서로 테스트 완료 처리를 수행한다.
func (pm *ProcessManager) runTestTicket(
	ctx context.Context,
	ticket model.RunningTicket,
	processKey string,
	identifier string,
	releaseIdentifier func(),
) error {
	if strings.TrimSpace(pm.config.MCPURL) == "" {
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		return fmt.Errorf("테스트 모드는 MCP URL이 필요합니다: .ai-toolkit.json mcpUrl 또는 .mcp.json works-ticket.url을 설정하세요")
	}

	pickupCtx, pickupCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer pickupCancel()
	pickupResult, pickupErr := pm.pickupByMode(pickupCtx, ticket)
	if pickupErr != nil {
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		go func() {
			reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer reportCancel()
			api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error",
				"테스트 모드 pickup API 호출 실패: "+pickupErr.Error())
		}()
		return fmt.Errorf("테스트 모드 티켓 pickup 실패 (ticketKey='%s'): %w", ticket.TicketKey, pickupErr)
	}
	if !pickupResult.Claimed {
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		logging.Info("테스트 모드 스킵: '%s' 티켓을 선점하지 못했습니다 (reason='%s')", ticket.TicketKey, pickupResult.Reason)
		return nil
	}

	pm.mu.Lock()
	if _, exists := pm.running[processKey]; exists {
		pm.mu.Unlock()
		releaseIdentifier()
		pm.releaseSlot(ticket.Mode)
		logging.Info("테스트 모드 스킵: pickup 후 '%s' 티켓이 이미 등록됐습니다", processKey)
		return nil
	}
	pm.running[processKey] = nil
	pm.mu.Unlock()

	logging.Info("테스트 모드 실행 시작: ticketKey='%s' mode='%s' delay='%s'", ticket.TicketKey, ticket.Mode, pm.testMode.CompletionDelay)

	pm.wg.Add(1)
	go func() {
		defer pm.wg.Done()
		defer pm.releaseSlot(ticket.Mode)
		defer func() {
			pm.mu.Lock()
			delete(pm.running, processKey)
			if pm.runningIdentifiers[identifier] == processKey {
				delete(pm.runningIdentifiers, identifier)
			}
			pm.mu.Unlock()
		}()

		timer := time.NewTimer(pm.testMode.CompletionDelay)
		defer stopTestTimer(timer)
		select {
		case <-timer.C:
		case <-ctx.Done():
			logging.Info("테스트 모드 지연 대기 취소: ticketKey='%s'", ticket.TicketKey)
			return
		}

		completeCtx, completeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer completeCancel()
		if err := pm.completeTestTicket(completeCtx, ticket); err != nil {
			logging.Error("테스트 모드 완료 처리 실패 (ticketKey='%s', mode='%s'): %v", ticket.TicketKey, ticket.Mode, err)
			reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer reportCancel()
			api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error",
				"테스트 모드 완료 처리 실패: "+err.Error())
			return
		}
		logging.Info("테스트 모드 완료 처리 성공: ticketKey='%s' mode='%s'", ticket.TicketKey, ticket.Mode)
	}()

	return nil
}

func stopTestTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

// retryCompleteTicket 은 ValidateCompletion 실패 후 호출된다.
//
// AI가 complete_ticket 도구를 호출하지 않고 텍스트 응답으로 마무리했을 때,
// 즉시 오류를 보고하는 대신 MCP complete_ticket 을 최대 5회 천천히 재시도한다.
// 재시도 간격: 5s → 10s → 20s → 30s → 30s (총 최대 ~95초)
//
// lastText — AI가 마지막에 출력한 텍스트 블록. complete_ticket body로 사용한다.
//
//   빈 문자열이면 fallback 메시지를 사용한다.
//
// originalErr — ValidateCompletion이 반환한 원래 에러.
// 5회 모두 실패하면 originalErr 를 그대로 반환하여 기존 오류 보고 경로로 진행한다.
// 성공하면 nil 을 반환한다 (락 해제는 goroutine 끝에서 기존 코드가 수행).
func (pm *ProcessManager) retryCompleteTicket(
	ticket model.RunningTicket,
	lastText string,
	originalErr error,
) error {
	// complete_ticket body: AI 마지막 텍스트가 있으면 그대로, 없으면 자동 복구 안내 메시지
	body := lastText
	if body == "" {
		body = "AI 프로세스 자동 완료 처리 (complete_ticket 미호출 복구)"
	}

	arguments := map[string]string{
		"ticketKey": ticket.TicketKey,
		"body":      body,
	}

	// 재시도 간격: 5s, 10s, 20s, 30s, 30s
	// 처음 몇 초는 짧게 기다려 빠른 네트워크 오류 복구를 허용하고,
	// 이후에는 MCP 서버 부하를 고려해 간격을 늘린다.
	retryDelays := []time.Duration{
		5 * time.Second,
		10 * time.Second,
		20 * time.Second,
		30 * time.Second,
		30 * time.Second,
	}

	logging.Info(
		"[%s] complete_ticket 미호출 감지 — lazy retry 시작 (최대 %d회)",
		ticket.TicketKey,
		len(retryDelays),
	)

	for attempt, delay := range retryDelays {
		// 재시도 간격 대기 (첫 시도도 최소 5초 후 — 서버 상태 안정화 기다림)
		time.Sleep(delay)

		logging.Info(
			"[%s] complete_ticket 재시도 %d/%d ...",
			ticket.TicketKey,
			attempt+1,
			len(retryDelays),
		)

		// MCP 서버와의 HTTP 요청에 충분한 타임아웃 부여 (15초)
		callCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := pm.mcpClient.CallTool(callCtx, pm.config, "complete_ticket", arguments)
		cancel()

		if err == nil {
			// 복구 성공 — nil 반환하여 정상 완료 경로로 진행
			logging.Info(
				"[%s] complete_ticket 자동 복구 성공 (시도 %d/%d)",
				ticket.TicketKey,
				attempt+1,
				len(retryDelays),
			)
			return nil
		}

		logging.Info(
			"[%s] complete_ticket 재시도 %d/%d 실패: %v",
			ticket.TicketKey,
			attempt+1,
			len(retryDelays),
			err,
		)
	}

	// 5회 모두 실패 — 원래 검증 에러를 그대로 반환
	logging.Error(
		"[%s] complete_ticket 자동 복구 실패 (%d회 모두 실패) — 원래 오류 보고",
		ticket.TicketKey,
		len(retryDelays),
	)
	return originalErr
}

// completeTestTicket 은 모드별 테스트 완료 워크플로를 수행한다.
//
// 요구사항:
// - run:    MCP complete_ticket(body="테스트 동작 완료") → /agent/release-run-ticket-lock
// - plan:   MCP append_ticket(body="테스트 동작 완료")   → /agent/complete-plan-ticket
// - review: MCP add_comment(body="테스트 동작 완료")     → /agent/complete-code-review-ticket
func (pm *ProcessManager) completeTestTicket(ctx context.Context, ticket model.RunningTicket) error {
	arguments := map[string]string{
		"ticketKey": ticket.TicketKey,
		"body":      "테스트 동작 완료",
	}

	switch model.NormalizeTicketMode(ticket.Mode) {
	case model.TicketModePlan:
		if err := pm.mcpClient.CallTool(ctx, pm.config, "append_ticket", arguments); err != nil {
			return fmt.Errorf("MCP append_ticket 호출 실패: %w", err)
		}
		if err := api.CompletePlanTicket(ctx, pm.config, ticket.TicketKey); err != nil {
			return fmt.Errorf("plan 테스트 완료 API 호출 실패: %w", err)
		}
	case model.TicketModeReview:
		if err := pm.mcpClient.CallTool(ctx, pm.config, "add_comment", arguments); err != nil {
			return fmt.Errorf("MCP add_comment 호출 실패: %w", err)
		}
		if err := api.CompleteCodeReviewTicket(ctx, pm.config, ticket.TicketKey); err != nil {
			return fmt.Errorf("review 테스트 완료 API 호출 실패: %w", err)
		}
	default:
		if err := pm.mcpClient.CallTool(ctx, pm.config, "complete_ticket", arguments); err != nil {
			return fmt.Errorf("MCP complete_ticket 호출 실패: %w", err)
		}
		if err := api.ReleaseRunTicketLock(ctx, pm.config, ticket.TicketKey); err != nil {
			return fmt.Errorf("run 테스트 락 해제 API 호출 실패: %w", err)
		}
	}

	return nil
}

// redactSensitiveCLIArg 는 실행 옵션 로그에 인증 토큰이 노출되지 않도록 마스킹한다.
// Codex는 MCP 설정을 -c mcp_servers.<name>.url="..." 형태로 전달하므로,
// URL query에 포함된 x-user-key 같은 비밀값이 그대로 로그에 찍히지 않게 해야 한다.
func redactSensitiveCLIArg(arg string) string {
	redacted := arg
	for _, key := range []string{"x-user-key", "bearer_token", "access_token", "api_key"} {
		redacted = redactQueryValue(redacted, key)
	}
	return redacted
}

func redactQueryValue(value string, key string) string {
	prefix := key + "="
	index := strings.Index(value, prefix)
	if index < 0 {
		return value
	}

	start := index + len(prefix)
	end := start
	for end < len(value) {
		switch value[end] {
		case '&', '"', '\'':
			return value[:start] + "****" + value[end:]
		default:
			end++
		}
	}
	return value[:start] + "****"
}

// completeCommentOnlyTicket 은 add_comment 기반 작업 완료 후 백엔드 정리 API를 호출한다.
func (pm *ProcessManager) completeCommentOnlyTicket(ctx context.Context, ticket model.RunningTicket) error {
	if model.IsReviewTicketMode(ticket.Mode) {
		return api.CompleteCodeReviewTicket(ctx, pm.config, ticket.TicketKey)
	}
	return api.CompletePlanTicket(ctx, pm.config, ticket.TicketKey)
}

// cleanupFailedCommentOnlyTicket 은 댓글형 프로세스 실패 시 UI 재시도를 막는 stale 상태를 정리한다.
// 계획/코드 리뷰 댓글 작성이 실패했거나 프로세스가 강제 종료된 경우에도 해당 플래그 false와
// 큐 dequeue가 수행되어 사용자가 다시 요청할 수 있다.
func (pm *ProcessManager) cleanupFailedCommentOnlyTicket(ticket model.RunningTicket, processErr error) {
	completeCtx, completeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer completeCancel()
	if err := pm.completeCommentOnlyTicket(completeCtx, ticket); err != nil {
		logging.Error("댓글형 작업 실패 정리 실패 (ticketKey='%s', mode='%s'): %v", ticket.TicketKey, ticket.Mode, err)
		reportCtx, reportCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer reportCancel()
		api.ReportRunEvent(reportCtx, pm.config, ticket.TicketKey, ticket.Mode, "error",
			"댓글형 작업 실패 후 상태 정리에 실패했습니다: "+err.Error())
		return
	}
	logging.Info("댓글형 작업 실패 정리 성공: ticketKey='%s' mode='%s' (processError=%v)", ticket.TicketKey, ticket.Mode, processErr)
}

// createLogFile 은 AI CLI 프로세스의 stdout/stderr를 기록할 로그 파일을 생성한다.
// 로그 파일은 프로젝트 루트의 logs/ai-toolkit/ 디렉토리에 저장된다.
// 파일명 형식: {processKey}-{yyyyMMdd-HHmmss}.log
func (pm *ProcessManager) createLogFile(processKey string) (*os.File, error) {
	logDir := filepath.Join(pm.projectRoot, "logs", "ai-toolkit")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return nil, fmt.Errorf("로그 디렉토리 생성 실패: %w", err)
	}

	timestamp := time.Now().Format("20060102-150405")
	// 파일명에서 콜론(:)은 Windows에서 허용되지 않으므로 밑줄(_)로 대체
	safeKey := strings.ReplaceAll(processKey, ":", "_")
	logPath := filepath.Join(logDir, fmt.Sprintf("%s-%s.log", safeKey, timestamp))

	f, err := os.Create(logPath)
	if err != nil {
		return nil, fmt.Errorf("로그 파일 생성 실패 (%s): %w", logPath, err)
	}

	return f, nil
}

// RunningCount 는 현재 실행 중인 프로세스 수를 반환한다.
func (pm *ProcessManager) RunningCount() int {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return len(pm.running)
}

// RunningProcessKeys 는 현재 실행 중인 프로세스 키 목록을 반환한다.
func (pm *ProcessManager) RunningProcessKeys() []string {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	keys := make([]string, 0, len(pm.running))
	for k := range pm.running {
		keys = append(keys, k)
	}
	return keys
}

// StopAll 은 실행 중인 모든 프로세스를 종료하고 running 맵을 즉시 비운다.
// [수정 이유] 기존 코드는 Kill 후 맵을 비우지 않아서:
//   - goroutine의 delete()와 race condition 발생
//   - 종료 직후 RunningCount()가 여전히 > 0을 반환
//
// 이제 Kill 후 즉시 맵을 새로 할당하여 문제를 방지한다.
func (pm *ProcessManager) StopAll() {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	for processKey, cmd := range pm.running {
		if cmd != nil && cmd.Process != nil {
			logging.Info("프로세스 종료 요청: ticketKey='%s'", processKey)
			if err := cmd.Process.Kill(); err != nil {
				logging.Error("프로세스 종료 실패 (ticketKey='%s'): %v", processKey, err)
			}
		}
	}

	// Kill 후 즉시 맵을 비운다 — goroutine이 나중에 delete()를 시도해도 안전하다
	// (이미 새 맵이므로 기존 processKey에 대한 delete는 no-op)
	pm.running = make(map[string]*exec.Cmd)
	pm.runningIdentifiers = make(map[string]string)
}

// Shutdown 은 모든 프로세스를 종료하고 goroutine이 완료될 때까지 대기한다.
// [수정 이유] 기존 time.Sleep(2초) 대신 WaitGroup 기반으로 변경하여:
//   - 모든 goroutine이 빠르게 종료되면 즉시 반환 (불필요한 대기 제거)
//   - timeout 내에 종료되지 않으면 로그를 남기고 반환 (무한 대기 방지)
func (pm *ProcessManager) Shutdown(timeout time.Duration) {
	pm.StopAll()

	// WaitGroup을 사용하여 모든 goroutine의 완료를 대기
	done := make(chan struct{})
	go func() {
		pm.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		logging.Info("모든 프로세스가 정상 종료되었습니다")
	case <-time.After(timeout):
		logging.Info("타임아웃(%s): 일부 프로세스가 아직 종료되지 않았습니다", timeout)
	}
}

// buildPrompt 는 티켓에 맞는 AI 에이전트 프롬프트를 반환한다.
//
// 우선순위:
//  1. pm.config.PromptTemplate 이 설정된 경우: 사용자 지시를 치환한 뒤 RUN 완료 필수 지시를 덧붙인다.
//  2. 미설정(빈 문자열)인 경우: 기본 하드코딩 작업 지시와 RUN 완료 필수 지시를 함께 반환한다.
//
// .ai-toolkit.json 예시:
//
//	"promptTemplate": "{ticketKey} 티켓을 확인하고 작업을 수행하세요. ..."
func (pm *ProcessManager) buildPrompt(ticket model.RunningTicket) string {
	if model.IsPlanTicketMode(ticket.Mode) {
		return pm.buildPlanPrompt(ticket)
	}
	if model.IsReviewTicketMode(ticket.Mode) {
		return pm.buildReviewPrompt(ticket)
	}

	// .ai-toolkit.json에 promptTemplate이 설정된 경우: {ticketKey} 플레이스홀더 치환
	if pm.config.PromptTemplate != "" {
		prompt := pm.config.PromptTemplate
		prompt = strings.ReplaceAll(prompt, "{ticketKey}", ticket.TicketKey)
		return prompt + "\n\n" + buildRunCompletionInstruction(ticket.TicketKey)
	}

	// promptTemplate 미설정 → 기본 프롬프트 사용 (하위 호환)
	defaultPrompt := fmt.Sprintf(
		"%s 티켓을 확인하고 작업을 수행하세요.(티켓 댓글에 작업계획이 있다면 충분히 검토하고 진행하세요.)"+
			"개발 완료 후 커밋하고, 커밋된 내용을 코드 리뷰하세요. "+
			"중요 개발사항이 미완료되었다면 마무리 작업을 진행하고, "+
			"최종 코드 리뷰 후 문제가 없으면 추가 커밋하세요.(code-reviewer 서브에이전트가 존재하면 이용하세요.)"+
			"혹시 변경된 파일 중 커밋되지 않은 내용이 있는지 확인 후 빠짐없이 커밋하세요.",
		ticket.TicketKey,
	)
	return defaultPrompt + "\n\n" + buildRunCompletionInstruction(ticket.TicketKey)
}

// buildRunCompletionInstruction 은 RUN 모드에서 반드시 지켜야 하는 완료 절차를 생성한다.
// 사용자 promptTemplate이 있더라도 이 지시는 덧붙여서 complete_ticket 누락으로 인한
// in_progress 정체와 후처리 검증 실패를 방지한다.
func buildRunCompletionInstruction(ticketKey string) string {
	return fmt.Sprintf(
		"RUN 완료 필수 절차:\n"+
			"1. 모든 파일 수정, 테스트, 코드 리뷰, 커밋 확인이 끝난 마지막 단계에서만 MCP complete_ticket 도구를 정확히 1회 호출하세요.\n"+
			"2. 일반 텍스트 응답이나 요약 작성은 티켓 완료로 인정되지 않습니다. %s 티켓은 complete_ticket 호출이 성공해야만 done 상태가 됩니다.\n"+
			"3. complete_ticket body에는 완료 보고서 또는 코드 리뷰 보고서를 작성하고, 보고서 상단에는 어떤 모델과 추론 수준을 사용했는지 적으세요.\n"+
			"4. complete_ticket 호출 전에 최종 응답만 작성하고 종료하지 마세요.\n"+
			"5. 텔레그램으로 완료 보고서 전송을 한 번 시도하되, 설정 오류가 있으면 전송하지 마세요.",
		ticketKey,
	)
}

// buildPlanPrompt 는 티켓 작업 계획만 작성하도록 AI CLI에 전달할 프롬프트를 만든다.
func (pm *ProcessManager) buildPlanPrompt(ticket model.RunningTicket) string {
	const defaultPlanPrompt = "계획을 작성할때는 무엇을, 어떻게, 왜 작업할지 이유를 작성하세요.\n" +
		"분석한 핵심 맥락이 소실되지 않도록 인수인계 하듯이 상세히 설명하여 작성해야 합니다.\n" +
		"문서 마지막에는 작업 완료 조건을 체크할 수 있도록 한다\n" +
		"절대 파일을 수정하지 말것"

	planPrompt := pm.config.PlanPrompt
	if planPrompt == "" {
		planPrompt = defaultPlanPrompt
	}
	planPrompt = strings.ReplaceAll(planPrompt, "{ticketKey}", ticket.TicketKey)

	return fmt.Sprintf(
		"%s 티켓의 작업 계획을 작성하세요.\n"+
			"먼저 MCP get_ticket_detail 도구로 티켓 본문과 댓글을 확인하세요.\n"+
			"아래 지침을 반드시 따르세요.\n\n%s\n\n"+
			"작업 계획 작성이 끝나면 MCP append_ticket 도구를 사용해 %s 티켓 본문에 계획을 추가하세요.\n"+
			"작성된 계획은 요약된 내용 말고 plan 모드에서 작성된 내용 그대로 본문에 추가해야 합니다.\n\n"+
			"계획 작성 모드에서는 complete_ticket을 호출하지 말고, 티켓 상태도 변경하지 마세요.",
		ticket.TicketKey,
		planPrompt,
		ticket.TicketKey,
	)
}

// buildReviewPrompt 는 티켓 요구사항 검증 → 코드 리뷰 → 개선 + 커밋 흐름으로 AI CLI에 전달할 프롬프트를 만든다.
func (pm *ProcessManager) buildReviewPrompt(ticket model.RunningTicket) string {
	// 기본 리뷰 지침:
	// - 요구사항 기준 구현 완성도 검증 우선
	// - 버그/보안/성능/테스트 누락 확인
	// - 개선 필요 부분은 직접 수정 + 커밋
	const defaultReviewPrompt = "코드 리뷰는 티켓 요구사항 기준으로 구현 완성도를 우선 검증하세요.\n" +
		"버그·회귀 위험·보안/성능 문제·테스트 누락을 확인하세요.\n" +
		"개선이 필요한 코드는 직접 수정하고 커밋하세요.\n" +
		"관련 파일과 라인을 근거로 리뷰 내용을 작성하세요."

	reviewPrompt := pm.config.ReviewPrompt
	if reviewPrompt == "" {
		reviewPrompt = defaultReviewPrompt
	}
	reviewPrompt = strings.ReplaceAll(reviewPrompt, "{ticketKey}", ticket.TicketKey)

	return fmt.Sprintf(
		// 1단계: 티켓 전체 내용(본문 + 댓글) 조회로 요구사항 파악
		"%s 티켓의 코드 리뷰를 수행하세요.\n"+
			"1. MCP get_ticket_detail 도구로 티켓 본문과 댓글을 모두 확인하세요.\n"+
			"2. 티켓 요구사항 대비 구현이 올바르게 이루어졌는지 검증하세요.\n"+
			"3. 중복된 코드가 없이 재활용 가능한 구조여야 합니다. (같은 기능이거나 비슷한 로직을 사용한 함수가 재활용될 수 있어야 합니다.)\n"+
			"4. 아래 지침에 따라 코드 리뷰를 수행하세요.\n\n%s\n\n"+
			// 4단계: 리뷰 결과를 바탕으로 실제 개선 수행 후 커밋
			"5. 개선이 필요한 부분이 있으면 직접 코드를 수정하고 커밋하세요.\n"+
			// 5단계: background 하위 작업까지 모두 끝난 뒤 최종 댓글을 1회만 남기도록 강하게 제약한다.
			"6. background subagent나 read_agent를 사용했다면 해당 결과를 모두 읽고 반영하기 전에는 MCP add_comment를 호출하지 마세요.\n"+
			"7. MCP add_comment는 모든 수정, 커밋, 테스트, 하위 에이전트 결과 반영이 끝난 마지막 단계에서만 정확히 1회 호출하세요.\n"+
			"8. 중간 진행 상황 댓글, 임시 리뷰 댓글, 후속 정정 댓글을 추가로 남기지 마세요. review 실행 1회당 댓글은 1개만 허용됩니다.\n"+
			// 8단계: 리뷰 결과와 개선 내용을 댓글로 기록
			"9. 최종 시점에 MCP add_comment 도구를 사용해 %s 티켓에 "+
			"코드 리뷰 결과와 개선 내용을 댓글로 작성하세요.\n\n"+
			"10. 텔레그램으로 완료 보고서를 전송해주세요.(전송을 한번 시도해보고 오류가 있다면 설정이 안되있을 수 있으니 보내지 마세요.)\n"+
			// complete_ticket은 시스템이 api.CompleteCodeReviewTicket으로 자동 처리하므로 AI가 호출하지 않는다.
			"리뷰 모드에서는 complete_ticket을 호출하지 말고, 티켓 상태도 변경하지 마세요.",
		ticket.TicketKey,
		reviewPrompt,
		ticket.TicketKey,
	)
}
