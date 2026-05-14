package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ToolkitConfig 는 .ai-toolkit.json 파일의 구조
// ai-toolkit 자체 설정 (API URL, 인증 정보, 프롬프트 템플릿)을 담는다.
// .mcp.json과 분리하여 Claude/Copilot/Codex CLI의 MCP 스키마 검증 충돌을 방지한다.
type ToolkitConfig struct {
	APIURL         string `json:"apiUrl"`         // API 베이스 URL (예: "https://liveaicoding.com/apiv1")
	UserHP         string `json:"userHp"`         // 사용자 전화번호 (x-user-hp 헤더 값)
	UserKey        string `json:"userKey"`        // 사용자 인증 키 (x-user-key 헤더 값)
	MCPURL         string `json:"mcpUrl"`         // (선택) 테스트 모드에서 직접 호출할 Streamable HTTP MCP URL
	ProjectKey     string `json:"projectKey"`     // (선택) 이 프로젝트 루트에서 처리할 티켓 키 prefix
	Identifier     string `json:"identifier"`     // (선택) 사용하지 않음 — 서버가 티켓별 identifier를 전달한다
	PromptTemplate string `json:"promptTemplate"` // (선택) AI 에이전트 프롬프트 템플릿 ({ticketKey} 플레이스홀더 사용)
	PlanPrompt     string `json:"plan_prompt"`    // (선택) 계획 작성 전용 프롬프트 ({ticketKey} 플레이스홀더 사용 가능)
	ReviewPrompt   string `json:"review_prompt"`  // (선택) 코드 리뷰 전용 프롬프트 ({ticketKey} 플레이스홀더 사용 가능)
}

// AppConfig 는 애플리케이션 실행에 필요한 설정을 담는 구조체
type AppConfig struct {
	APIURL         string // API 베이스 URL
	UserHP         string // x-user-hp 헤더 값
	UserKey        string // x-user-key 헤더 값
	ProjectRoot    string // .mcp.json 이 위치한 프로젝트 루트 절대 경로 (AI CLI 실행 디렉토리)
	Provider       string // AI 프로바이더 이름 ("claude", "copilot", "codex", 기본: "claude")
	MCPConfigPath  string // .mcp.json 파일의 절대 경로 (Copilot의 --additional-mcp-config에 사용)
	MCPURL         string // 테스트 모드에서 MCP tools/call을 직접 보낼 Streamable HTTP MCP URL
	ProjectKey     string // (선택) 설정되면 ticketKey가 ProjectKey + "_" prefix를 가진 티켓만 처리
	Identifier     string // (선택) 사용하지 않음 — 서버가 티켓별 identifier를 전달한다
	PromptTemplate string // (선택) .ai-toolkit.json의 promptTemplate — 빈 문자열이면 기본 하드코딩 프롬프트 사용
	PlanPrompt     string // (선택) .ai-toolkit.json의 plan_prompt — 빈 문자열이면 기본 계획 프롬프트 사용
	ReviewPrompt   string // (선택) .ai-toolkit.json의 review_prompt — 빈 문자열이면 기본 코드 리뷰 프롬프트 사용
}

// ─────────────────────────────────────────────────────
// config.go — .ai-toolkit.json 설정 파일 파싱
//
// ai-toolkit 자체 설정(.ai-toolkit.json)과 MCP 서버 설정(.mcp.json)을 분리하여
// Claude/Copilot/Codex CLI의 MCP 스키마 검증 충돌을 방지한다.
//
// .ai-toolkit.json: API URL, 인증 정보 (ai-toolkit 자체 사용)
// .mcp.json: 순수 MCP 서버 설정 (지원하는 AI CLI에 전달)
// ─────────────────────────────────────────────────────

// loadConfig 는 프로젝트 루트의 .ai-toolkit.json을 읽어
// API URL과 인증 정보를 AppConfig로 반환한다.
// 또한 같은 디렉토리의 .mcp.json 경로를 MCPConfigPath에 설정하여
// Copilot CLI의 --additional-mcp-config 옵션에 사용할 수 있도록 한다.
//
// .ai-toolkit.json 구조 예시:
//
//	{
//	  "apiUrl": "https://liveaicoding.com/apiv1",
//	  "userHp": "01012345678",
//	  "userKey": "sk-wt-...",
//	  "projectKey": "WORKS_AUTH"
//	}
func Load() (*AppConfig, error) {
	// 프로젝트 루트 디렉토리 탐색 순서:
	// 1. 실행 바이너리 기준 상위 디렉토리
	// 2. 현재 작업 디렉토리의 상위 디렉토리 (개발 환경 대비)
	projectRoot, err := findProjectRoot()
	if err != nil {
		return nil, err
	}

	// .ai-toolkit.json 파일 읽기
	toolkitPath := filepath.Join(projectRoot, ".ai-toolkit.json")
	data, err := os.ReadFile(toolkitPath)
	if err != nil {
		return nil, fmt.Errorf(".ai-toolkit.json 파일을 읽을 수 없습니다 (경로: %s): %w", toolkitPath, err)
	}

	// JSON 파싱
	var toolkitConfig ToolkitConfig
	if err := json.Unmarshal(data, &toolkitConfig); err != nil {
		return nil, fmt.Errorf(".ai-toolkit.json 파싱 실패: %w", err)
	}

	// 필수 필드 검증
	if toolkitConfig.APIURL == "" {
		return nil, fmt.Errorf(".ai-toolkit.json에 'apiUrl'이 설정되어 있지 않습니다")
	}
	if toolkitConfig.UserHP == "" {
		return nil, fmt.Errorf(".ai-toolkit.json에 'userHp'가 설정되어 있지 않습니다")
	}
	if toolkitConfig.UserKey == "" {
		return nil, fmt.Errorf(".ai-toolkit.json에 'userKey'가 설정되어 있지 않습니다")
	}

	// .mcp.json 경로 설정 (Copilot CLI의 --additional-mcp-config에 사용)
	mcpConfigPath := filepath.Join(projectRoot, ".mcp.json")
	mcpURL, err := ResolveMCPURL(toolkitConfig.MCPURL, mcpConfigPath)
	if err != nil {
		return nil, err
	}

	return &AppConfig{
		APIURL:         toolkitConfig.APIURL,
		UserHP:         toolkitConfig.UserHP,
		UserKey:        toolkitConfig.UserKey,
		ProjectRoot:    projectRoot,
		MCPConfigPath:  filepath.Clean(mcpConfigPath),
		MCPURL:         mcpURL,
		ProjectKey:     strings.TrimSpace(toolkitConfig.ProjectKey),
		Identifier:     strings.TrimSpace(toolkitConfig.Identifier),
		PromptTemplate: toolkitConfig.PromptTemplate, // 빈 문자열이면 runner에서 기본 프롬프트 사용
		PlanPrompt:     toolkitConfig.PlanPrompt,     // 빈 문자열이면 runner에서 기본 계획 프롬프트 사용
		ReviewPrompt:   toolkitConfig.ReviewPrompt,   // 빈 문자열이면 runner에서 기본 코드 리뷰 프롬프트 사용
	}, nil
}

// findProjectRoot 는 .ai-toolkit.json이 위치한 프로젝트 루트 디렉토리를 탐색한다.
// 탐색 순서:
// 1. 실행 바이너리 기준 상위 디렉토리 (배포 환경: ai-toolkit/ai-toolkit 바이너리)
// 2. 현재 작업 디렉토리의 상위 디렉토리 (개발 환경: go run ./ai-toolkit)
func findProjectRoot() (string, error) {
	// 1. 실행 바이너리 기준 상위 디렉토리 탐색
	execPath, err := os.Executable()
	if err == nil {
		execDir := filepath.Dir(execPath)
		candidate := filepath.Clean(filepath.Join(execDir, ".."))
		configPath := filepath.Join(candidate, ".ai-toolkit.json")
		if _, err := os.Stat(configPath); err == nil {
			return candidate, nil
		}
	}

	// 2. 현재 작업 디렉토리의 상위 디렉토리 탐색 (개발 환경 대비)
	cwd, err := os.Getwd()
	if err == nil {
		candidate := filepath.Clean(filepath.Join(cwd, ".."))
		configPath := filepath.Join(candidate, ".ai-toolkit.json")
		if _, err := os.Stat(configPath); err == nil {
			return candidate, nil
		}
	}

	return "", fmt.Errorf(".ai-toolkit.json 파일을 찾을 수 없습니다 (실행 파일 상위 및 작업 디렉토리 상위를 탐색함)")
}

// WebSocketURL 은 API URL에서 WebSocket 연결 URL을 도출한다.
// http → ws, https → wss 로 프로토콜을 변환하고 /agent-ws 경로를 추가한다.
func (c *AppConfig) WebSocketURL() string {
	wsURL := c.APIURL
	wsURL = strings.Replace(wsURL, "https://", "wss://", 1)
	wsURL = strings.Replace(wsURL, "http://", "ws://", 1)
	return wsURL + "/agent-ws"
}

// ShouldProcessTicketKey 는 로컬 projectKey 설정 기준으로 이 티켓을 처리할지 판단한다.
// projectKey가 비어 있으면 하위 호환을 위해 모든 티켓을 처리한다.
func (c *AppConfig) ShouldProcessTicketKey(ticketKey string) bool {
	projectKey := strings.TrimSpace(c.ProjectKey)
	if projectKey == "" {
		return true
	}

	// 단순 prefix가 아니라 "projectKey + _" 경계로 비교해 WORKS와 WORKS_AUTH를 구분한다.
	return strings.HasPrefix(strings.TrimSpace(ticketKey), projectKey+"_")
}

// mcpConfigFile 는 .mcp.json에서 지원하는 두 가지 서버 맵 이름을 모두 표현한다.
// - mcpServers: Claude/Copilot/Codex에서 일반적으로 쓰는 표준 이름
// - servers: 일부 MCP 클라이언트가 사용하는 축약 이름
type mcpConfigFile struct {
	MCPServers map[string]mcpServerConfig `json:"mcpServers"`
	Servers    map[string]mcpServerConfig `json:"servers"`
}

type mcpServerConfig struct {
	URL string `json:"url"`
}

// ResolveMCPURL 은 테스트 모드가 직접 호출할 MCP URL을 결정한다.
//
// 우선순위:
//  1. .ai-toolkit.json 의 mcpUrl
//  2. .mcp.json 의 mcpServers.works-ticket.url
//  3. .mcp.json 의 servers.works-ticket.url
//
// .mcp.json이 없는 것은 정상 바이너리 하위 호환을 위해 오류로 보지 않고 빈 문자열을 반환한다.
// 반면 파일이 존재하지만 JSON이 깨졌다면 잘못된 설정이므로 명확한 오류를 반환한다.
func ResolveMCPURL(toolkitMCPURL string, mcpConfigPath string) (string, error) {
	if trimmed := strings.TrimSpace(toolkitMCPURL); trimmed != "" {
		return trimmed, nil
	}

	cleanPath := filepath.Clean(mcpConfigPath)
	data, err := os.ReadFile(cleanPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf(".mcp.json 파일을 읽을 수 없습니다 (경로: %s): %w", cleanPath, err)
	}

	var parsed mcpConfigFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", fmt.Errorf(".mcp.json 파싱 실패: %w", err)
	}

	if server, ok := parsed.MCPServers["works-ticket"]; ok {
		if trimmed := strings.TrimSpace(server.URL); trimmed != "" {
			return trimmed, nil
		}
	}
	if server, ok := parsed.Servers["works-ticket"]; ok {
		if trimmed := strings.TrimSpace(server.URL); trimmed != "" {
			return trimmed, nil
		}
	}

	return "", nil
}
