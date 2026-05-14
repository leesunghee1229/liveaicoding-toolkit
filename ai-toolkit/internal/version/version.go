// Package version 은 ai-toolkit 클라이언트의 버전 정보를 정의한다.
//
// 서버의 GET /agent/configInfo 엔드포인트가 반환하는 requiredVersion과
// 이 상수를 비교하여 버전 호환성을 검증한다.
//
// 버전 업데이트 방법:
//   - 서버 측 REQUIRED_TOOLKIT_VERSION 상수와 동기화하여 변경
//   - 서버 버전과 정확히 일치해야 ai-toolkit이 정상 실행된다 (exact match)
package version

// Version 은 현재 ai-toolkit 클라이언트의 버전 문자열이다.
// 서버의 requiredVersion과 정확히 일치해야 실행이 허용된다.
//
// 변경 시 주의사항:
//   - 서버 AgentService.REQUIRED_TOOLKIT_VERSION과 반드시 동기화할 것
//   - Semantic Versioning(semver) 형식을 따르되, 비교는 exact match 방식으로 수행한다
const Version = "1.0.0"
