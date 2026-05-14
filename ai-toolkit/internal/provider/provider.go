package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"ai-mvp/ai-toolkit/internal/model"
)

// ─────────────────────────────────────────────────────
// provider.go — AI CLI 프로바이더 추상화 (Strategy Pattern)
//
// Claude CLI, Copilot CLI, Codex CLI를 동일한 인터페이스로 추상화하여
// 실행 시 --provider 플래그로 전환할 수 있도록 한다.
// 기본 프로바이더: Claude (하위 호환성 보장)
// ─────────────────────────────────────────────────────

// 지원하는 프로바이더 상수
const (
	ProviderClaude  = "claude"  // 기본 프로바이더
	ProviderCopilot = "copilot" // GitHub Copilot CLI
	ProviderCodex   = "codex"   // OpenAI Codex CLI
)

// AIProvider 는 AI CLI 도구의 공통 인터페이스를 정의한다.
// Claude CLI, Copilot CLI, Codex CLI는 각각 이 인터페이스를 구현한다.
type AIProvider interface {
	// Name 은 프로바이더 식별 이름을 반환한다 ("claude", "copilot", "codex")
	Name() string

	// BuildCommand 는 프롬프트를 실행할 CLI 명령을 구성한다.
	// prompt: 에이전트에게 전달할 작업 프롬프트
	// projectRoot: 명령을 실행할 작업 디렉토리 (프로젝트 루트)
	// mcpConfigPath: .mcp.json 파일의 절대 경로 (Copilot의 --additional-mcp-config 에 사용)
	// mode: 실행할 티켓 모드 ("run" 또는 "plan")
	// model: 실행 시 선택된 AI 모델 이름 (빈 문자열이면 기본 모델 사용)
	// effort: 실행 시 선택된 effort 레벨 (빈 문자열이면 기본값 사용)
	BuildCommand(
		prompt string,
		projectRoot string,
		mcpConfigPath string,
		mode string,
		aiModel string,
		effort string,
	) *exec.Cmd

	// SupportsStreamParsing 은 구조화된 스트림 JSON 파싱을 지원하는지 반환한다.
	// true: Claude처럼 system/assistant/result 이벤트를 파싱 가능
	// false: raw JSONL 로깅만 수행 (Copilot 초기 지원)
	SupportsStreamParsing() bool
}

// ─────────────────────────────────────────────────────
// ClaudeProvider — Claude CLI 프로바이더
//
// 명령 형식:
//   [RUN/REVIEW]  claude -p "{prompt}" --verbose --output-format stream-json --dangerously-skip-permissions
//   [PLAN]        claude -p "{prompt}" --verbose --output-format stream-json --permission-mode plan
//
// 기존 ai-toolkit의 동작을 그대로 유지한다.
// ─────────────────────────────────────────────────────

// ClaudeProvider 는 Anthropic Claude CLI를 사용하는 프로바이더이다.
type ClaudeProvider struct{}

// Name 은 프로바이더 이름 "claude"를 반환한다.
func (p *ClaudeProvider) Name() string {
	return ProviderClaude
}

// BuildCommand 는 Claude CLI 명령을 구성한다.
// --verbose: 상세 출력 활성화
// --output-format stream-json: NDJSON 스트림 형식 출력 (StreamLogger가 파싱)
// --dangerously-skip-permissions: RUN·REVIEW 티켓에서 모든 권한 확인 생략 (파일 수정 + 커밋 가능)
// --permission-mode plan: PLAN 티켓 전용 — 파일 수정 없이 계획 작성만 수행
// --model {model}: 선택된 모델 (빈 문자열이면 생략 → CLI 기본 모델 사용)
// --effort {effort}: 선택된 effort 레벨 (빈 문자열이면 생략)
func (p *ClaudeProvider) BuildCommand(
	prompt string,
	projectRoot string,
	mcpConfigPath string,
	mode string,
	aiModel string,
	effort string,
) *exec.Cmd {
	_ = mcpConfigPath

	args := []string{
		"-p", prompt,
		"--verbose",
		"--output-format", "stream-json",
	}

	// PLAN 티켓만 읽기 중심 permission mode를 사용한다.
	// REVIEW·RUN 티켓은 파일 수정 + 커밋이 필요하므로 전체 권한 우회 플래그를 유지한다.
	if model.IsPlanTicketMode(mode) {
		args = append(args, "--permission-mode", "plan")
	} else {
		args = append(args, "--dangerously-skip-permissions")
	}

	// model이 지정된 경우에만 --model 플래그 추가
	if aiModel != "" {
		args = append(args, "--model", aiModel)
	}

	// effort가 지정된 경우에만 --effort 플래그 추가
	if effort != "" {
		args = append(args, "--effort", effort)
	}

	cmd := exec.Command("claude", args...)
	// 프로젝트 루트에서 실행 — claude가 해당 프로젝트 컨텍스트를 인식할 수 있도록 한다
	cmd.Dir = projectRoot
	return cmd
}

// SupportsStreamParsing 은 Claude의 stream-json이 구조화된 파싱을 지원함을 반환한다.
func (p *ClaudeProvider) SupportsStreamParsing() bool {
	return true
}

// ─────────────────────────────────────────────────────
// CopilotProvider — GitHub Copilot CLI 프로바이더
//
// 명령 형식:
//   [RUN/REVIEW]  copilot -p "{prompt}" --yolo --output-format json --no-ask-user -s
//                 [--additional-mcp-config @{mcpConfigPath}]
//   [PLAN]        copilot -p "{prompt}" --plan --allow-all-tools --output-format json --no-ask-user -s
//                 [--additional-mcp-config @{mcpConfigPath}]
//
// --yolo: 모든 권한 허용 (= --allow-all-tools --allow-all-paths --allow-all-urls)
// --plan: plan 모드로 시작 (파일 수정 제한)
// --allow-all-tools: MCP 도구 포함 모든 도구 자동 승인 (비대화형 모드 필수)
//   PLAN 모드에서 --plan 만 사용하면 MCP 도구 호출 시 "Permission denied" 오류 발생.
//   --allow-all-tools 를 함께 사용해야 MCP 도구가 자동 승인된다.
// --output-format json: JSONL 형식 출력 (줄 단위 JSON 객체)
// --no-ask-user: 사용자 질문 비활성화 (자율 모드)
// -s: 에이전트 응답만 출력 (스크립트 모드, 통계 제외)
// --additional-mcp-config: MCP 서버 설정 파일 경로 전달
//
// 출력 포맷 일관성:
//   Copilot CLI는 내부적으로 OpenAI 계열(GPT-4o, o3 등)과 Claude 계열 모델을 모두 지원하지만,
//   CLI가 출력하는 JSONL 이벤트 포맷은 모델 종류와 무관하게 항상 동일하다.
//   (assistant.reasoning, assistant.turn_end, result, item.completed 등)
//   따라서 StreamLogger는 --model 선택값과 상관없이 parseCodexLine으로 처리할 수 있다.
// ─────────────────────────────────────────────────────

// CopilotProvider 는 GitHub Copilot CLI를 사용하는 프로바이더이다.
type CopilotProvider struct{}

// Name 은 프로바이더 이름 "copilot"를 반환한다.
func (p *CopilotProvider) Name() string {
	return ProviderCopilot
}

// BuildCommand 는 Copilot CLI 명령을 구성한다.
// PLAN 티켓만 --plan 으로 읽기 중심 실행을 제한하고,
// REVIEW·RUN 티켓은 파일 수정 + 커밋이 필요하므로 --yolo 로 full write 권한을 허용한다.
// --output-format json: JSONL 형식 출력
// --no-ask-user: 에이전트가 사용자에게 질문하지 않고 자율적으로 작업
// -s (--silent): 통계 없이 에이전트 응답만 출력 (스크립트 모드)
// --model {model}: 선택된 모델 (빈 문자열이면 생략)
// --effort {effort}: 선택된 effort 레벨 (빈 문자열이면 생략)
func (p *CopilotProvider) BuildCommand(
	prompt string,
	projectRoot string,
	mcpConfigPath string,
	mode string,
	aiModel string,
	effort string,
) *exec.Cmd {
	args := []string{
		"-p", prompt,
		"--output-format", "json",
		"--no-ask-user",
		"-s",
	}

	// PLAN 티켓만 읽기 중심 권한으로 제한하고,
	// REVIEW·RUN 티켓은 파일 수정 + 커밋이 필요하므로 --yolo 를 사용한다.
	// PLAN 모드: --plan (파일 수정 제한) + --allow-all-tools (MCP 도구 자동 승인)
	//   --plan 만 사용하면 MCP 도구 호출 시 "Permission denied and could not request
	//   permission from user" 오류가 발생하므로 --allow-all-tools 가 반드시 필요하다.
	if model.IsPlanTicketMode(mode) {
		args = append(args, "--plan", "--allow-all-tools")
	} else {
		args = append(args, "--yolo")
	}

	// model이 지정된 경우에만 --model 플래그 추가
	if aiModel != "" {
		args = append(args, "--model", aiModel)
	}

	// effort가 지정된 경우에만 --effort 플래그 추가
	if effort != "" {
		args = append(args, "--effort", effort)
	}

	// .mcp.json 파일이 존재하면 MCP 서버 설정을 Copilot에 전달한다.
	// Copilot CLI의 --additional-mcp-config는 @접두사로 파일 경로를 지정한다.
	if mcpConfigPath != "" {
		// Copilot CLI는 프로젝트 루트에서 실행되므로 상대 경로로 변환 시도
		relPath, err := filepath.Rel(projectRoot, mcpConfigPath)
		if err != nil {
			// 상대 경로 변환 실패 시 절대 경로 사용
			relPath = mcpConfigPath
		}
		args = append(args, "--additional-mcp-config", "@"+relPath)
	}

	cmd := exec.Command("copilot", args...)
	// 프로젝트 루트에서 실행 — copilot이 해당 프로젝트 컨텍스트를 인식할 수 있도록 한다
	cmd.Dir = projectRoot
	return cmd
}

// SupportsStreamParsing 은 false를 반환한다.
// Copilot CLI는 전용 parseCopilotLine() 파서로 처리되며,
// 이 함수가 false이면 parseRawLine() → parseCopilotLine() 경로를 통해 파싱된다.
func (p *CopilotProvider) SupportsStreamParsing() bool {
	return false
}

// ─────────────────────────────────────────────────────
// CodexProvider — OpenAI Codex CLI 프로바이더
//
// 명령 형식:
//   [RUN/REVIEW]  codex --ask-for-approval never exec --cd "{projectRoot}" --json --sandbox danger-full-access "{prompt}"
//   [PLAN]        codex --ask-for-approval never exec --cd "{projectRoot}" --json --sandbox read-only "{prompt}"
//
// Codex CLI의 추론 수준은 전용 --effort 플래그가 아니라
// -c model_reasoning_effort="..." 설정 오버라이드로 전달한다.
// ─────────────────────────────────────────────────────

// CodexProvider 는 OpenAI Codex CLI를 사용하는 프로바이더이다.
type CodexProvider struct{}

// mcpJSONConfig 는 프로젝트 루트의 .mcp.json 중 Codex에 전달할 수 있는
// MCP 서버 정의만 파싱한다. Claude/Copilot 호환 필드는 그대로 두되,
// Codex config.toml 오버라이드로 변환 가능한 transport 필드만 사용한다.
type mcpJSONConfig struct {
	MCPServers map[string]mcpJSONServer `json:"mcpServers"`
}

type mcpJSONServer struct {
	URL     string            `json:"url"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

// Name 은 프로바이더 이름 "codex"를 반환한다.
func (p *CodexProvider) Name() string {
	return ProviderCodex
}

// BuildCommand 는 Codex CLI 명령을 구성한다.
// --ask-for-approval never: Codex CLI에서는 exec 서브커맨드 옵션이 아니라
//
//	전역 옵션이므로 반드시 exec 앞에 배치해야 한다.
//
// codex exec: 비대화형 헤드리스 실행 모드
// --json: 이벤트를 JSONL 형식으로 출력하여 로그 파일에 원본을 남김
// --sandbox danger-full-access: RUN·REVIEW 티켓에서 파일 수정 + 커밋 권한 제공
// --sandbox read-only: PLAN 티켓은 파일 변경 없이 계획 작성에 집중하도록 읽기 전용 실행
// --model {model}: 선택 모델이 있을 때만 전달
// -c model_reasoning_effort="{effort}": 선택 추론 수준이 있을 때만 전달
func (p *CodexProvider) BuildCommand(
	prompt string,
	projectRoot string,
	mcpConfigPath string,
	mode string,
	aiModel string,
	effort string,
) *exec.Cmd {
	sandboxMode := "danger-full-access"
	// PLAN 티켓만 read-only sandbox 적용한다.
	// REVIEW·RUN 티켓은 파일 수정 + 커밋이 필요하므로 danger-full-access를 유지한다.
	if model.IsPlanTicketMode(mode) {
		sandboxMode = "read-only"
	}

	args := []string{
		"--ask-for-approval", "never",
		"exec",
		"--cd", projectRoot,
		"--json",
		"--sandbox", sandboxMode,
	}

	args = append(args, buildCodexMCPConfigOverrides(mcpConfigPath)...)

	if aiModel != "" {
		args = append(args, "--model", aiModel)
	}

	if effort != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", effort))
	}

	args = append(args, prompt)

	cmd := exec.Command("codex", args...)
	// 프로젝트 루트에서 실행 — Codex가 작업 디렉토리와 --cd 값을 모두 동일하게 인식하도록 한다.
	cmd.Dir = projectRoot
	return cmd
}

// buildCodexMCPConfigOverrides 는 .mcp.json을 Codex CLI의 -c config override로 변환한다.
// Codex exec에는 Claude의 --mcp-config나 Copilot의 --additional-mcp-config 같은
// 파일 전달 옵션이 없어서, mcp_servers.<name>.* 설정을 명령 인자로 주입해야 한다.
// default_tools_approval_mode="approve" 는 headless exec에서 MCP 도구 호출이
// 승인 프롬프트를 기다리다 "user cancelled MCP tool call"로 실패하지 않도록 한다.
func buildCodexMCPConfigOverrides(mcpConfigPath string) []string {
	if strings.TrimSpace(mcpConfigPath) == "" {
		return nil
	}

	data, err := os.ReadFile(mcpConfigPath)
	if err != nil {
		return nil
	}

	var config mcpJSONConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil
	}
	if len(config.MCPServers) == 0 {
		return nil
	}

	names := make([]string, 0, len(config.MCPServers))
	for name := range config.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)

	overrides := make([]string, 0, len(names)*8)
	for _, name := range names {
		server := config.MCPServers[name]
		prefix := "mcp_servers." + tomlDottedKeyPart(name) + "."
		hasTransport := false

		if strings.TrimSpace(server.URL) != "" {
			overrides = append(overrides, "-c", prefix+"url="+strconv.Quote(server.URL))
			hasTransport = true
		} else if strings.TrimSpace(server.Command) != "" {
			overrides = append(overrides, "-c", prefix+"command="+strconv.Quote(server.Command))
			hasTransport = true
			if len(server.Args) > 0 {
				overrides = append(overrides, "-c", prefix+"args="+tomlStringArray(server.Args))
			}
			if len(server.Env) > 0 {
				envKeys := make([]string, 0, len(server.Env))
				for key := range server.Env {
					envKeys = append(envKeys, key)
				}
				sort.Strings(envKeys)
				for _, key := range envKeys {
					overrides = append(overrides, "-c", prefix+"env."+tomlDottedKeyPart(key)+"="+strconv.Quote(server.Env[key]))
				}
			}
		}

		if hasTransport {
			overrides = append(overrides, "-c", prefix+"default_tools_approval_mode=\"approve\"")
		}
	}

	return overrides
}

func tomlDottedKeyPart(key string) string {
	if key != "" {
		for _, r := range key {
			if (r >= 'a' && r <= 'z') ||
				(r >= 'A' && r <= 'Z') ||
				(r >= '0' && r <= '9') ||
				r == '_' ||
				r == '-' {
				continue
			}
			return strconv.Quote(key)
		}
		return key
	}
	return strconv.Quote(key)
}

func tomlStringArray(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, strconv.Quote(value))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

// SupportsStreamParsing 은 Claude의 stream-json parseLine() 파싱을 사용하지 않음을 나타낸다.
// Codex는 parseRawLine() → parseCodexLine() 경로로 자체 JSONL 스키마를 파싱한다.
func (p *CodexProvider) SupportsStreamParsing() bool {
	return false
}

// NewAIProvider 는 프로바이더 이름에 해당하는 AIProvider 인스턴스를 반환한다.
// 지원하지 않는 프로바이더 이름이면 nil과 false를 반환한다.
func NewAIProvider(name string) (AIProvider, bool) {
	switch name {
	case ProviderClaude:
		return &ClaudeProvider{}, true
	case ProviderCopilot:
		return &CopilotProvider{}, true
	case ProviderCodex:
		return &CodexProvider{}, true
	default:
		return nil, false
	}
}
