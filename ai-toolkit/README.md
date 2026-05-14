# AI Toolkit

Go 기반 헤드리스 AI 에이전트 실행기.  
WebSocket으로 실행 이벤트를 받고, 60초 polling을 폴백으로 사용하면서 각 티켓에 대해 AI CLI(Claude, Copilot, Codex)를 헤드리스 모드로 실행합니다.
별도 바이너리 `ai-toolkit-test`는 같은 pickup 흐름을 사용하지만 실제 AI CLI를 실행하지 않고 MCP/API 완료 흐름만 검증합니다.

## 참고 링크

- Live AI Coding YouTube: https://www.youtube.com/@liveaicoding

## 전제 조건

- **AI CLI** 중 하나 이상 설치 및 PATH에 등록:
  - **Claude CLI** (`claude`) — 기본 프로바이더
  - **GitHub Copilot CLI** (`copilot`) — 옵션 프로바이더
  - **OpenAI Codex CLI** (`codex`) — 옵션 프로바이더
- 프로젝트 루트에 `.ai-toolkit.json`, `.mcp.json` 설정 파일 존재
- `ai-toolkit-test` 사용 시 `.ai-toolkit.json`의 `mcpUrl` 또는 `.mcp.json`의 `works-ticket.url` 필요
- 소스에서 직접 빌드할 경우 Go `1.25.0` 기준으로 맞추는 것을 권장

## 빠른 실행

Go를 설치하지 않고도 사전 빌드된 ZIP으로 바로 실행할 수 있습니다.

- `PowerShell`, `cmd`: `ai-toolkit-windows-amd64.zip`
- `WSL`: `ai-toolkit-linux-amd64.zip`

공통 절차:

1. GitHub Actions artifact 또는 GitHub Release asset에서 사용하는 환경에 맞는 ZIP을 받습니다.
2. ZIP 안의 실행 파일(`ai-toolkit`, `ai-toolkit-test`)을 **이 저장소의 `ai-toolkit` 폴더**에 둡니다.
3. 프로젝트 루트에 `.ai-toolkit.json`, `.mcp.json`이 있는지 확인합니다.
4. 사용하는 셸에 맞는 명령으로 실행합니다.

중요:

- 실행 파일을 다른 폴더에 두면 현재 설정 탐색 로직상 `.ai-toolkit.json`을 찾지 못할 수 있습니다.
- 가장 안전한 배치는 `프로젝트루트/ai-toolkit/ai-toolkit.exe` 또는 `프로젝트루트/ai-toolkit/ai-toolkit`입니다.

## 빌드

```bash
cd ai-toolkit
go build -o ai-toolkit ./cmd/ai-toolkit
go build -o ai-toolkit-test ./cmd/ai-toolkit-test
```

## 테스트

```bash
cd ai-toolkit
go test ./...
```

패키지별로 빠르게 확인할 때는 `go test ./internal/runner`, `go test ./internal/provider`처럼 대상 패키지를 좁혀 실행합니다.

## 실행

### WSL

WSL에서는 Linux 바이너리가 들어있는 `ai-toolkit-linux-amd64.zip`을 사용합니다.

```bash
cd ai-toolkit

# 기본 실행 (Claude 사용)
chmod +x ./ai-toolkit
./ai-toolkit

# Copilot CLI로 실행
./ai-toolkit --provider copilot

# Codex CLI로 실행
./ai-toolkit --provider codex

# 테스트 실행 모드 (실제 AI CLI 미실행)
chmod +x ./ai-toolkit-test
./ai-toolkit-test
```

WSL 안에서 `claude`, `copilot`, `codex`가 Linux PATH에 잡혀 있어야 합니다.

WSL에 Go가 설치되어 있고 소스에서 직접 빌드하고 싶다면 아래 경로를 사용합니다.

```bash
cd ai-toolkit
go build -o ai-toolkit ./cmd/ai-toolkit
go build -o ai-toolkit-test ./cmd/ai-toolkit-test
./ai-toolkit
```

### PowerShell

PowerShell에서는 Windows 실행 파일이 들어있는 `ai-toolkit-windows-amd64.zip`을 사용합니다.

```powershell
cd ai-toolkit

# 기본 실행 (Claude 사용)
.\ai-toolkit.exe

# Copilot CLI로 실행
.\ai-toolkit.exe --provider copilot

# Codex CLI로 실행
.\ai-toolkit.exe --provider codex

# 테스트 실행 모드 (실제 AI CLI 미실행)
.\ai-toolkit-test.exe
```

### 명령 프롬프트(cmd)

명령 프롬프트(cmd)에서는 Windows 실행 파일이 들어있는 `ai-toolkit-windows-amd64.zip`을 사용합니다.

```bat
cd ai-toolkit

REM 기본 실행 (Claude 사용)
ai-toolkit.exe

REM Copilot CLI로 실행
ai-toolkit.exe --provider copilot

REM Codex CLI로 실행
ai-toolkit.exe --provider codex

REM 테스트 실행 모드 (실제 AI CLI 미실행)
ai-toolkit-test.exe
```

### 소스 빌드 실행

Go가 설치된 환경에서는 기존처럼 소스에서 직접 빌드해 실행할 수 있습니다.

```bash
cd ai-toolkit
go build -o ai-toolkit ./cmd/ai-toolkit
go build -o ai-toolkit-test ./cmd/ai-toolkit-test
./ai-toolkit
```

### CLI 옵션

| 옵션         | 기본값   | 설명                                              |
| ------------ | -------- | ------------------------------------------------- |
| `--provider` | `claude` | AI 프로바이더 선택 (`claude`, `copilot`, `codex`) |

`ai-toolkit-test`도 하위 호환을 위해 같은 `--provider` 플래그를 받지만 실제 AI CLI를 실행하지 않으므로 provider 값은 완료 흐름에 영향을 주지 않습니다.

## 동작 방식

```
┌──────────────┐    POST /agent/running-tickets    ┌──────────┐
│  ai-toolkit  │ ───────────────────────────────▸  │  Backend │
│  (Go binary) │ ◂───────────────────────────────  │  API     │
└──────┬───────┘   [{ticketKey}, ...]              └──────────┘
       │
       │  ticketKey별 1개 프로세스만 실행
       │  --provider 옵션에 따라 AI CLI 선택
       ▼
  [Claude RUN/REVIEW]  claude -p "{프롬프트}" --verbose --output-format stream-json --dangerously-skip-permissions
  [Claude PLAN]        claude -p "{프롬프트}" --verbose --output-format stream-json --permission-mode plan
  [Copilot RUN/REVIEW] copilot -p "{프롬프트}" --output-format json --no-ask-user -s --yolo --additional-mcp-config @.mcp.json
  [Copilot PLAN]       copilot -p "{프롬프트}" --output-format json --no-ask-user -s --plan --allow-all-tools --additional-mcp-config @.mcp.json
  [Codex RUN/REVIEW]   codex --ask-for-approval never exec --cd "{프로젝트루트}" --json --sandbox danger-full-access -c mcp_servers.<name>.url="..." -c mcp_servers.<name>.default_tools_approval_mode="approve" "{프롬프트}"
  [Codex PLAN]         codex --ask-for-approval never exec --cd "{프로젝트루트}" --json --sandbox read-only -c mcp_servers.<name>.url="..." -c mcp_servers.<name>.default_tools_approval_mode="approve" "{프롬프트}"
```

1. **설정 로드**: 실행 바이너리 상위 디렉토리 또는 현재 작업 디렉토리 상위를 프로젝트 루트로 탐색한 뒤 `.ai-toolkit.json`을 읽고, 같은 루트의 `.mcp.json` 경로와 MCP URL을 함께 결정합니다.
2. **프로바이더 선택**: `--provider` 플래그로 Claude(기본), Copilot, Codex 중 하나를 선택합니다.
3. **버전 체크**: 시작 직후 `GET /agent/configInfo`를 호출해 서버가 요구하는 `ai-toolkit` 버전과 현재 바이너리의 `internal/version.Version`이 정확히 일치하는지 확인합니다.
4. **60초 폴링 + WebSocket 폴백**: WebSocket을 주 채널로 사용하고, polling은 누락 방지용 폴백으로 함께 사용합니다.
   - 서버는 `works_task_queue`(task_type='run_ticket', status='pending') 기반으로 응답하므로
      전체 티켓 테이블을 스캔하지 않아 폴링이 가볍다.
   - polling 시에는 `POST /agent/running-tickets`, `POST /agent/planning-tickets`, `POST /agent/code-review-tickets`를 각각 호출해 run / plan / review 대기 작업을 함께 수집합니다.
   - 응답에는 서버가 검증한 담당 AI 워커 `identifier`가 포함되며, identifier가 없는 작업은 실행하지 않는다.
   - `projectKey`가 설정된 경우 `ticketKey`가 `projectKey + "_"`로 시작하는 티켓만 처리한다.
   - WebSocket 재연결 또는 Redis subscriber 이상 상태 감지 시 즉시 polling을 다시 수행해 놓친 이벤트를 보상합니다.
5. **프로세스 실행**: 각 티켓에 대해 선택된 AI CLI 명령을 헤드리스로 실행합니다.
   - run / review 모드는 쓰기 가능한 실행 경로를 사용하고, plan 모드는 읽기 중심 옵션으로 제한합니다.
   - Claude provider는 plan 티켓일 때 `--permission-mode plan`을 사용하고, run / review 티켓은 `--dangerously-skip-permissions`를 유지합니다.
   - Copilot provider는 plan 티켓일 때 `--plan --allow-all-tools`를 사용하고, run / review 티켓은 `--yolo`를 사용합니다.
   - Codex provider는 `codex exec`를 사용하며, run / review 티켓은 `danger-full-access`, plan 티켓은 `read-only` sandbox로 실행합니다.
   - Codex provider는 `.mcp.json`의 `mcpServers`를 Codex `-c mcp_servers.<name>.*` 오버라이드로 변환하고, headless MCP 호출이 승인 대기에서 취소되지 않도록 `default_tools_approval_mode="approve"`를 함께 전달한다.
   - 티켓 모드별 기본 프롬프트는 run / plan / review로 분리되어 있으며, `.ai-toolkit.json`의 `promptTemplate`, `plan_prompt`, `review_prompt`로 덮어쓸 수 있습니다.
6. **동시성 제어**: 같은 `ticketKey`와 같은 AI 워커 `identifier`에 대한 중복 실행을 로컬에서 먼저 막고, 이어서 backend pickup API로 최종 선점을 확인합니다.
7. **Graceful Shutdown + 로그**: `Ctrl+C` 또는 `SIGTERM` 시 실행 중인 프로세스를 정리하고 종료하며, 각 프로세스의 raw 로그는 `logs/ai-toolkit/{processKey}-{timestamp}.log`에 저장됩니다.

### 테스트 실행 모드 (`ai-toolkit-test`)

`ai-toolkit-test`는 운영 큐/락/완료 API를 안전하게 검증하기 위한 별도 바이너리입니다.

1. 정상 바이너리와 동일하게 WebSocket 이벤트와 polling으로 대기 티켓을 찾습니다.
2. 모드별 pickup API(`/agent/pickup-ticket`, `/agent/pickup-plan-ticket`, `/agent/pickup-code-review-ticket`)로 일감을 선점합니다.
3. pickup 성공 후 기본 30초를 기다립니다.
4. 실제 AI CLI는 실행하지 않고 MCP Streamable HTTP `/mcp`에 `tools/call`을 직접 보냅니다.
   - `run`: `complete_ticket` body `테스트 동작 완료` 호출 후 `/agent/release-run-ticket-lock`
   - `plan`: `append_ticket` body `테스트 동작 완료` 호출 후 `/agent/complete-plan-ticket`
   - `review`: `add_comment` body `테스트 동작 완료` 호출 후 `/agent/complete-code-review-ticket`
5. 완료/실패 여부와 무관하게 로컬 running marker, identifier lock, semaphore를 정리해 다음 일감을 계속 처리할 수 있게 합니다.

MCP URL은 아래 우선순위로 결정합니다.

1. `.ai-toolkit.json`의 `mcpUrl`
2. `.mcp.json`의 `mcpServers.works-ticket.url`
3. `.mcp.json`의 `servers.works-ticket.url`

URL query에 `x-user-key`가 포함되어 있어도 ai-toolkit 로그에는 전체 URL을 출력하지 않습니다.

### 프로바이더별 CLI 옵션 매핑

| 기능          | Claude CLI                                  | Copilot CLI                          | Codex CLI                                 |
| ------------- | ------------------------------------------- | ------------------------------------ | ----------------------------------------- |
| 프롬프트 실행 | `-p "{prompt}"`                             | `-p "{prompt}"`                      | `exec "{prompt}"`                         |
| 권한 우회     | `--dangerously-skip-permissions` (run / review 티켓) | `--yolo` (run / review 티켓) | `--sandbox danger-full-access` (run / review 티켓) |
| 출력 형식     | `--output-format stream-json`               | `--output-format json`               | `--json`                                  |
| 상세 출력     | `--verbose`                                 | (기본)                               | JSONL 이벤트                              |
| 자율 모드     | (기본)                                      | `--no-ask-user`                      | `--ask-for-approval never`                |
| 스크립트 모드 | -                                           | `-s`                                 | `exec`                                    |
| 계획 모드     | `--permission-mode plan` (plan 티켓일 때만) | `--plan` (plan 티켓일 때만)          | `--sandbox read-only` (plan 티켓일 때만)  |
| 도구 자동 승인 | -                                          | `--allow-all-tools` (plan 티켓일 때만) | `-c mcp_servers.*.default_tools_approval_mode="approve"` |
| 모델 선택     | `--model`                                   | `--model`                            | `--model`                                 |
| 추론 수준     | `--effort`                                  | `--effort`                           | `-c model_reasoning_effort="..."`         |
| MCP 설정      | 자동 인식                                   | `--additional-mcp-config @.mcp.json` | `.mcp.json` → `-c mcp_servers.*` 변환     |

## .ai-toolkit.json 설정 예시

`.ai-toolkit.json`의 `identifier`는 Run/계획 라우팅에 사용하지 않는다.
Run/계획은 티켓 담당 AI 워커 `identifier`가 필수이며, backend가 Redis 채널 라우팅과 전역 동시성 제어 키로 사용한다.

`projectKey`는 하나의 PC에서 여러 프로젝트 루트의 ai-toolkit을 동시에 실행할 때 사용하는 선택 필드다.
설정하면 polling과 WebSocket 이벤트 모두에서 `ticketKey`가 `projectKey + "_"` prefix를 가진 티켓만 감지/실행한다.
예를 들어 `projectKey: "LIVEAI_PREOPEN1"`은 `LIVEAI_PREOPEN1_144`를 처리하지만 `LIVEAI_PREOPEN_144`나 `WORKS_AUTH_1`은 처리하지 않는다.
미설정 시에는 기존처럼 모든 프로젝트 티켓을 처리한다.

추가 지원 필드:

| 필드 | 필수 | 설명 |
| --- | --- | --- |
| `apiUrl` | 예 | backend Agent API base URL (`/agent/*` 엔드포인트가 붙는 기준 URL) |
| `userHp` | 예 | `x-user-hp` 헤더 값 |
| `userKey` | 예 | `x-user-key` 헤더 값 |
| `mcpUrl` | 아니오 | 테스트 모드에서 직접 호출할 Streamable HTTP MCP URL |
| `projectKey` | 아니오 | 특정 프로젝트 prefix 티켓만 처리하기 위한 필터 |
| `identifier` | 아니오 | 현재 실행 라우팅에는 사용하지 않음. 설정되어도 참고 로그만 남김 |
| `promptTemplate` | 아니오 | run 티켓 프롬프트 템플릿 (`{ticketKey}` 치환 지원) |
| `plan_prompt` | 아니오 | plan 티켓 지침 템플릿 (`{ticketKey}` 치환 지원) |
| `review_prompt` | 아니오 | review 티켓 지침 템플릿 (`{ticketKey}` 치환 지원) |

```json
{
  "apiUrl": "http://localhost:8080",
  "userHp": "01012345678",
  "userKey": "01012345678_key",
  "mcpUrl": "http://localhost:8082/mcp",
  "projectKey": "WORKS_AUTH",
  "promptTemplate": "{ticketKey} 티켓을 확인하고 작업을 수행하세요.",
  "plan_prompt": "왜 이 작업이 필요한지와 완료 조건까지 포함해 계획을 작성하세요.",
  "review_prompt": "티켓 요구사항 기준으로 구현 완성도와 회귀 위험을 검토하세요."
}
```

## 로그 출력 예시

```
[2026-03-22 11:30:00] INFO:  ========================================
[2026-03-22 11:30:00] INFO:  AI Toolkit 시작
[2026-03-22 11:30:00] INFO:  ========================================
[2026-03-22 11:30:00] INFO:  AI 프로바이더: claude
[2026-03-22 11:30:00] INFO:  설정 로드 완료: API URL = http://localhost:8080
[2026-03-22 11:30:00] INFO:  버전 체크 통과: 1.0.0
[2026-03-22 11:30:00] INFO:  폴링 시작 (간격: 1m0s, WebSocket 폴백)
[2026-03-22 11:30:00] INFO:  대기 티켓 1건 발견
[2026-03-22 11:30:00] INFO:  실행 시작: ticketKey='WORKS1_GRP1_2'
[2026-03-22 11:30:00] INFO:  로그 파일: ./logs/ai-toolkit/ticket_WORKS1_GRP1_2-20260322-113000.log
[2026-03-22 11:30:10] INFO:  현재 실행 중: [ticket:WORKS1_GRP1_2]
[2026-03-22 11:30:10] DEBUG: 대기 중인 티켓 없음
```

## 파일 구조

| 경로                      | 역할                                                                 |
| ------------------------- | -------------------------------------------------------------------- |
| `cmd/ai-toolkit`          | 실행 바이너리 엔트리포인트. 실제 로직은 `internal/app`에 위임        |
| `cmd/ai-toolkit-test`     | 테스트 실행 바이너리 엔트리포인트. AI CLI 대신 MCP/API 완료 처리     |
| `internal/app`            | CLI 플래그 파싱, 메인 이벤트 루프, WebSocket + polling orchestration |
| `internal/api`            | Agent REST API 클라이언트                                            |
| `internal/config`         | `.ai-toolkit.json` 설정 로드와 WebSocket URL 계산                    |
| `internal/logger`         | AI CLI 스트림 출력 파싱 및 완료 워크플로 검증                        |
| `internal/logging`        | 여러 패키지에서 공유하는 timestamp 기반 콘솔 로깅                    |
| `internal/mcpclient`      | 테스트 모드의 Streamable HTTP MCP `tools/call` 클라이언트            |
| `internal/model`          | API 응답, 티켓 모드, pickup 결과 등 공유 데이터 구조                 |
| `internal/provider`       | Claude/Copilot/Codex CLI 명령 구성 전략                              |
| `internal/runner`         | AI CLI 프로세스 실행, 동시성 제어, pickup/cleanup 처리               |
| `internal/testutil`       | 테스트에서 공유하는 설정/fixture 헬퍼                                |
| `internal/wsclient`       | `/agent-ws` WebSocket 연결과 이벤트 수신                             |
| `tests/integration`       | 여러 패키지를 가로지르는 black-box/integration 테스트 위치           |

빠른 unit test는 검증 대상 패키지 옆에 둡니다. 패키지 내부 구현에 접근해야 하는 테스트를 억지로 `tests/`로 옮기면 불필요한 public API가 늘어나므로, `tests/integration`은 외부 동작만 검증하는 테스트에 사용합니다.
