# Integrated Recorder CHZZK Source Plugin

**상태: Development / Experimental**

CHZZK의 익명 공개 라이브 방송을 Integrated Recorder Adapter Protocol v1 `hls` MediaSource로 해석하는 독립 Go Source Plugin입니다. 방송 탐색, 상태 확인, 재생 주소 확인, 제목 메타데이터 갱신, 주소 refresh를 제공합니다.

## 역할과 책임 경계

이 플러그인은 CHZZK API를 조회해 현재 방송과 HLS master manifest URL을 찾고, 방송 식별자와 플랫폼 메타데이터를 반환합니다. HLS master/playlist 파싱, rendition 선택, 세그먼트 다운로드와 재시도, 녹화 수명주기, archive, ordinal/gap/integrity, VOD는 Core의 책임입니다. 플러그인은 미디어 세그먼트를 저장하거나 프록시하지 않으며 Core에 CHZZK 전용 처리를 요구하지 않습니다.

## 입력과 기능

입력은 `channel` 하나입니다. 값은 32자리 16진수 CHZZK channel ID 또는 다음과 같은 canonical live URL입니다.

```json
{"channel":"YOUR_32_HEX_CHANNEL_ID"}
```

```json
{"channel":"https://chzzk.naver.com/live/YOUR_32_HEX_CHANNEL_ID"}
```

설정 스키마는 비어 있습니다. 선언한 capability는 `resolve`, `watch`, `metadata`, `refresh`입니다. 방송 session은 channel ID가 아니라 CHZZK의 방송별 `liveId`로 식별합니다.

## CHZZK 처리 흐름

- `watch.check`와 `resolve`는 `live-detail`을 조회합니다. 유효한 `content:null` 또는 `status != OPEN`은 오프라인이며, HTTP/네트워크/형식 오류는 오프라인으로 취급하지 않습니다.
- 공개 라이브에서 `adult`가 참이면 `watch.check`는 방송 상태와 식별자만 반환합니다. 재생 주소를 요청하지 않습니다. `resolve`와 `refresh`는 익명 접근을 지원하지 않는 안전한 오류를 반환합니다.
- `timeMachineActive`가 참이면 `live-playback-json`을 조회하고 유효한 non-null playback JSON을 우선합니다. endpoint 요청이 실패하거나 응답/playback JSON이 malformed이거나 값이 null이면 `live-detail`의 playback JSON으로 돌아갑니다.
- `mediaId == "HLS"`이고 `protocol == "HLS"`인 항목만 지원합니다. 원래의 절대 HTTPS `path`를 변경 없이 `manifest_url`로 전달하며 adapter는 manifest를 직접 가져오거나 분석하지 않습니다.
- `openDate`는 한국 표준시(+09:00)로 변환해 watch의 `started_at`에 넣습니다. 없거나 파싱할 수 없으면 생략합니다. 방송별 `liveId`가 `session_ref`입니다.
- `metadata`는 같은 `liveId`의 현재 방송을 재확인하고 제목만 Protocol v1 metadata timeline으로 반환합니다. category, category value, channel name, 원본 open date는 MediaSource의 opaque `metadata`에 보존합니다.
- signed manifest query에서 디코딩한 `hdnts` 값의 `exp`를 찾으면 `refresh_policy.expires_at`에 설정합니다. refresh는 만료 300초 전을 권하고 HTTP 401/403에서 요청하도록 표시합니다. `refresh`는 같은 방송인지 확인하고 새 URL을 다시 조회합니다.

## 인증 및 지원 범위

첫 버전은 로그인 없이 볼 수 있는 공개 live만 대상으로 합니다. 로그인, 성인 인증, Naver 자격 증명, 비공개/제한 방송은 지원하지 않습니다. API 요청에는 JSON Accept와 Streamlink 기본 Firefox User-Agent를 사용하며 cookie나 Referer는 보내지 않습니다. HLS CDN에는 별도 media header를 전달하지 않습니다. 다시보기/VOD/clip은 지원하지 않습니다.

## Streamlink 참고와 HLS 한계

참고 구현은 Streamlink `master`의 [CHZZK plugin](https://github.com/streamlink/streamlink/blob/a8a66ecc83fc4665423c771e6d976bce4e4dcf65/src/streamlink/plugins/chzzk.py)이며 고정 commit은 `a8a66ecc83fc4665423c771e6d976bce4e4dcf65`입니다. 해당 구현은 time-machine playback의 `hdnts` 값을 받아 custom HLS worker에서 `.m4v` segment URL에 `__bgda__` query parameter를 추가합니다.

이번 검증에서 공개 라이브 두 건의 HLS manifest는 여러 rendition과 `.m4v` 세그먼트를 제공했습니다. 첫 방송의 같은 1 KiB segment range는 `__bgda__` 유무와 관계없이 HTTP 206을 반환했고 내용도 동일했습니다. 다른 방송도 직접 segment range 요청에서 HTTP 206을 반환했습니다. 따라서 현재 구현은 manifest를 Core에 그대로 넘깁니다. 이 관찰은 제한된 방송/요청에 대한 결과이며 모든 CHZZK 방송이나 향후 CDN 동작을 보장하지 않습니다. 세그먼트 서버가 per-segment URL 수정, 특수 header, cookie 또는 proxy를 요구하는 경우 Protocol v1 MediaSource로 그 동작을 표현할 수 없으며 이 플러그인은 이를 우회하지 않습니다.

## 개발 및 검증

Go 1.23 이상과 Adapter SDK `v0.2.1`을 사용합니다. 모든 Go cache는 workspace의 ignored `.research/` 아래에 둘 수 있습니다.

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

실제 기록 end-to-end 검증은 이 실험 구현의 범위에 포함하지 않았습니다. 단위 테스트는 `.example.test` 주소와 가짜 expiry만 사용합니다.
