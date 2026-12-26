# Integrated Recorder CHZZK Source Plugin

**상태: Experimental** · [공식 릴리스](https://github.com/integrated-recorder/source.chzzk/releases)

릴리스 태그에서 Linux amd64 및 arm64 실행 파일을 빌드하며, 어댑터 descriptor에 태그 버전을 기록합니다. 로컬 빌드 버전은 `0.1.1-dev`입니다.

CHZZK의 공개 및 시청 권한이 확인된 라이브 방송을 Integrated Recorder Adapter Protocol v1 `hls` MediaSource로 해석하는 독립 Go Source Plugin입니다. 방송 탐색, 상태 확인, 재생 주소 확인, 제목 메타데이터 갱신, 주소 refresh를 제공합니다.

## 역할과 책임 경계

이 플러그인은 CHZZK API를 조회해 현재 방송과 HLS master manifest URL을 찾고, 방송 식별자와 플랫폼 메타데이터를 반환합니다. HLS master/playlist 파싱, rendition 선택, 세그먼트 다운로드와 재시도, 녹화 수명주기, archive, ordinal/gap/integrity, historical acquisition/recovery, VOD는 Core의 책임입니다. 플러그인은 미디어 세그먼트를 저장하거나 프록시하지 않으며 Core에 CHZZK 전용 처리를 요구하지 않습니다.

## 입력과 기능

입력은 `channel` 하나입니다. 값은 32자리 16진수 channel ID, `/live/{id}`, 채널 홈 `/{id}`, 동영상 목록 `/{id}/videos`입니다. `chzzk.naver.com`과 `m.chzzk.naver.com`의 HTTP·HTTPS 주소를 받습니다. 라이브와 홈 URL에는 단독 `share=1` 또는 `from=share` query를 허용합니다. 동영상 목록 query는 `videoType=`, `sortType=LATEST`, `page=1`부터 `page=10000`까지 각 한 번만 허용합니다. fragment, 비표준 포트, user 정보, 인코딩 경로, 모르는 query, 개별 동영상 주소는 거절합니다. 입력된 URL은 요청하지 않고 channel ID만 추출하며 리다이렉트를 따라가지 않습니다.

```json
{"channel":"YOUR_32_HEX_CHANNEL_ID"}
```

```json
{"channel":"https://chzzk.naver.com/live/YOUR_32_HEX_CHANNEL_ID"}
```

```json
{"channel":"https://m.chzzk.naver.com/YOUR_32_HEX_CHANNEL_ID/videos?videoType=&sortType=LATEST&page=1"}
```

선택적 비밀 설정은 `NID_AUT`, `NID_SES`입니다. 선언한 capability는 `resolve`, `watch`, `metadata`, `refresh`, `resource_browse`입니다. 리소스 탐색은 CHZZK 공개 `/service/v1/lives?size=N` 목록의 익명 샘플만 사용하며 호출당 최대 20개입니다. 검색은 같은 샘플의 채널 이름과 라이브 제목을 대소문자 구분 없이 로컬 부분 문자열 검색합니다. 검색어를 CHZZK에 보내지 않고 cursor를 제공하지 않으며 성인 제한 또는 연령 확인 불가 항목은 제외합니다. 리소스에는 정규화한 채널 ID와 정제한 표시 이름만 들어갑니다. Core가 Resolve나 Watch에 `channel` 리소스를 제공하면 ID가 입력과 일치해야 합니다. ID와 URL 직접 입력은 계속 지원합니다. 방송 session은 channel ID가 아니라 CHZZK의 방송별 `liveId`로 식별합니다.

## CHZZK 처리 흐름

- `watch.check`와 `resolve`는 `live-detail`을 조회합니다. 유효한 `content:null` 또는 `status != OPEN`은 오프라인이며, HTTP/네트워크/형식 오류는 오프라인으로 취급하지 않습니다.
- 성인 방송은 인증된 live-detail 응답이 userAdultStatus=ADULT이고 재생 정보가 제공될 때만 허용합니다.
- `timeMachineActive`가 참이면 별도 time-machine playback source를 조회합니다. 응답에 유효한 HLS source가 있으면 해당 URL을 normal `manifest_url`과 `historical_manifest_url` 양쪽에 사용하고 `historical_availability.mode=manifest`를 선언합니다. 같은 URL을 두 용도로 쓰는 것은 의도된 동작입니다. Core는 이 manifest가 실제로 광고하는 historical coordinates를 관측합니다.
- time-machine playback API가 실패하거나 응답이 malformed/null이거나 유효한 HLS source가 없으면 `live-detail` playback으로 fallback합니다. 이 경우 historical capability와 historical-only request transform을 선언하지 않습니다. `timeMachineActive` flag만으로 과거 범위나 entitlement를 추론하지 않습니다.
- `mediaId == "HLS"`이고 `protocol == "HLS"`인 항목만 지원합니다. 원래의 절대 HTTPS `path`를 변경 없이 `manifest_url`로 전달하며 adapter는 manifest를 직접 가져오거나 분석하지 않습니다.
- `openDate`는 한국 표준시(+09:00)로 변환해 watch의 `started_at`에 넣습니다. 없거나 파싱할 수 없으면 생략합니다. 방송별 `liveId`가 `session_ref`입니다.
- `metadata`는 같은 `liveId`의 현재 방송을 재확인하고 제목만 Protocol v1 metadata timeline으로 반환합니다. category, category value, channel name, 원본 open date는 MediaSource의 opaque `metadata`에 보존합니다.
- `MediaSource.metadata`에는 Core가 명시적으로 읽을 수 있는 `integrated_recorder_public_v1` 객체가 있습니다. 공개 필드는 `channel_id`, `channel_name`이며 값이 있을 때 `title`, `category`, `started_at`을 추가합니다. 권한 확인이 끝난 뒤 방송의 `access`는 `public` 또는 `age_restricted`입니다. 이 값은 계정이나 프로필이 아니라 방송 특성을 나타냅니다. `started_at`은 CHZZK open date를 한국 표준시로 해석한 RFC3339 값입니다. 없는 선택 필드는 생략합니다. 기존 최상위 opaque metadata는 이 opt-in 계약에 포함되지 않습니다. 쿠키, 서명 URL, refresh 데이터는 포함하지 않습니다.
- signed manifest query에서 디코딩한 `hdnts` 값의 `exp`를 찾으면 `refresh_policy.expires_at`에 설정합니다. refresh는 만료 300초 전을 권하고 HTTP 401/403에서 요청하도록 표시합니다. `refresh`는 같은 `liveId`인지 확인하고 playback API를 다시 조회해 manifest URL, historical declaration, transform, expiry를 갱신합니다. 방송 종료 또는 교체 시 refresh는 오류를 반환하며, 이후 watch/resolve가 offline 또는 새 `liveId` session을 식별합니다.

## DVR/time-machine 상태

Streamlink reference는 선택한 time-machine playback source의 `.m4v` media 요청에 원본 `hdnts` query 값을 `__bgda__`로 복사합니다. Plugin은 이 동작을 Core SDK의 typed, media-scope URL transform으로 선언합니다. Scope가 URL path를 조건으로 삼지 않으므로 선택한 source의 모든 media URL에 적용될 수 있습니다. Plugin은 `.ts` suffix rewrite를 하지 않습니다.

Plugin은 window 길이, sequence range, time range를 하드코딩하지 않습니다. `timeMachineActive`가 참이고 time-machine playback API에서 유효한 HLS source를 얻은 경우에만 manifest mode capability를 선언합니다. 실제 extent는 현재 session의 manifest contents가 결정하며, anonymous playback API가 거부되면 historical capability를 선언하지 않습니다. Plugin은 manifest를 내려받거나 extent를 판정하지 않으며, Core가 manifest contents에서 recoverable coordinates를 관측합니다. Playback source가 사라지면 다음 resolve/refresh 결과에서 historical capability도 사라질 수 있습니다.

[Streamlink PR #6652](https://github.com/streamlink/streamlink/pull/6652)의 authenticated 30분 rewind 로그는 time-machine HLS가 과거 sequence를 광고할 수 있음을 보여줍니다. 이는 익명 session의 과거 범위나 길이를 보장하지 않습니다.

## 인증 및 지원 범위

본인이 시청 및 녹화할 권한이 있는 방송에만 사용하세요. 신뢰할 수 있는 HTTPS 환경의 CHZZK 설정에서 본인 세션의 두 값을 각각 입력하고 함께 저장하세요. 익명 공개 방송은 두 칸을 비워 둡니다. 녹화와 감시 사용자가 공유하는 설치 단위 계정이므로 신뢰할 수 없는 사용자와 공유하는 설치에는 등록하지 마세요. 쿠키는 네이버 API에만 전달하고 리다이렉트를 차단하며 CDN 요청에는 추가하지 않습니다.

Core 0.2.1은 일부 실패를 일반 오류로 표시합니다. 인증 필요는 로그인, 설정 필요는 누락·유효하지 않거나 만료된 두 값 교체, 추가 입력 필요는 네이버에서 성인 확인, 오프라인은 방송 종료 또는 미방송을 뜻합니다. 조치 후 중단된 감시를 재개하세요. 연결 해제 시 두 값을 모두 삭제합니다. Protocol v1 주소 갱신에는 직전 설정 전달 후 최대 2분 동안 플러그인 메모리의 값을 사용합니다. 프로세스 재시작 후 첫 메타데이터 조회 전에는 갱신이 실패할 수 있습니다. 즉시 폐기하려면 네이버에서도 세션을 종료하세요.

## Streamlink 참고와 HLS 동작

참고 구현은 Streamlink [CHZZK plugin](https://github.com/streamlink/streamlink/blob/a8a66ecc83fc4665423c771e6d976bce4e4dcf65/src/streamlink/plugins/chzzk.py)의 time-machine HLS 동작입니다. 해당 구현은 `.m4v` media URL에서 `__bgda__`가 없을 때 `hdnts` 값을 복사합니다. Core transform은 request scope 기준이며 path 조건을 표현하지 못하므로, 선택된 time-machine source의 media scope에만 bounded query copy를 선언합니다. Manifest, variant, init, key scope에는 적용하지 않습니다. `.ts -> .m4v` rewrite 근거는 확인되지 않아 구현하지 않습니다.

제한된 공개 live 검증에서 HLS manifest는 여러 rendition과 `.m4v` 세그먼트를 제공했습니다. 한 segment의 같은 1 KiB range는 `__bgda__` 유무와 관계없이 HTTP 206을 반환했고 내용도 같았습니다. 이 결과는 일부 현재 live 요청만 검증합니다. 실제 historical DVR fetch와 Core automatic recovery end-to-end는 아직 검증하지 않았습니다. Core가 manifest와 media bytes를 직접 획득하며, Plugin은 proxy나 downloader가 아닙니다.

## 개발 및 검증

Go 1.23 이상과 Adapter SDK `v0.4.0`을 사용합니다. 모든 Go cache는 workspace의 ignored `.research/` 아래에 둘 수 있습니다.

```sh
mkdir -p .research/gocache .research/gomodcache
export GOCACHE="$PWD/.research/gocache"
export GOMODCACHE="$PWD/.research/gomodcache"
export GOWORK=off

go test ./...
go test -race -count=1 ./...
go vet ./...
go build ./...
go build -o .research/integrated-recorder-adapter-chzzk ./cmd/integrated-recorder-adapter-chzzk
```

Core의 정확한 target ref에서 black-box conformance를 실행할 때:

```sh
go run /path/to/core/cmd/adapter-conformance --binary "$PWD/.research/integrated-recorder-adapter-chzzk"
```

Core의 manifest-mode 자동 recovery는 synthetic media source로 scheduler, sliding manifest, 저장 bytes/claim 보존, timeline ordinal을 검증했습니다. 실제 공개 CHZZK 방송과 이 plugin executable을 연결한 recording/DVR end-to-end smoke는 네트워크에서 CHZZK API DNS를 확인할 수 없어 미검증입니다. 단위 테스트는 `.example.test` 주소와 synthetic token/expiry만 사용합니다.

## 라이선스

이 프로젝트는 GNU Affero General Public License v3.0 (AGPL-3.0)에 따라 배포됩니다. 자세한 내용은 [LICENSE](LICENSE)를 참조하세요.
