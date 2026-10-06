# Integrated Recorder CHZZK Source Plugin

**Status: Development / Experimental**

A standalone Go Source Plugin that resolves anonymous public CHZZK live broadcasts to an Integrated Recorder Adapter Protocol v1 `hls` MediaSource. It provides live discovery, status checks, playback source resolution, title metadata refresh, and source refresh.

## Role and responsibility boundary

The plugin queries CHZZK APIs for the current broadcast and its HLS master manifest URL, then returns the broadcast identity and platform metadata. Core owns HLS master/playlist parsing, rendition selection, segment downloads and retries, recording lifecycle, archive, ordinal/gap/integrity handling, and VOD. The plugin does not save media segments or act as a proxy recorder, and Core does not need CHZZK-specific acquisition logic.

## Input and capabilities

The only input field is `channel`. It accepts a 32-character hexadecimal CHZZK channel ID or a canonical live URL:

```json
{"channel":"YOUR_32_HEX_CHANNEL_ID"}
```

```json
{"channel":"https://chzzk.naver.com/live/YOUR_32_HEX_CHANNEL_ID"}
```

The configuration schema is empty. Declared capabilities are `resolve`, `watch`, `metadata`, and `refresh`. A broadcast session is identified by CHZZK's broadcast-specific `liveId`, not by the channel ID.

## CHZZK flow

- `watch.check` and `resolve` query `live-detail`. A valid `content:null` or `status != OPEN` means offline. HTTP, network, and malformed-response failures are errors, never offline.
- For a public live broadcast with `adult=true`, `watch.check` returns status and identity without requesting playback media. `resolve` and `refresh` return a safe error because anonymous playback is unsupported.
- When `timeMachineActive` is true, the plugin requests `live-playback-json` and prefers a valid non-null playback document. If the endpoint fails, its response or playback JSON is malformed, or the value is null, it falls back to the playback JSON from `live-detail`.
- Only an entry with both `mediaId == "HLS"` and `protocol == "HLS"` is supported. The original absolute HTTPS `path` is passed unchanged as `manifest_url`; the adapter does not fetch or parse the manifest.
- `openDate` is parsed in Korea Standard Time (+09:00) and returned as watch `started_at`. An absent or invalid date is omitted. The broadcast `liveId` becomes `session_ref`.
- `metadata` rechecks that the same `liveId` is still live and returns only the current title through the Protocol v1 metadata timeline. Category, category value, channel name, and the original open date remain in opaque `MediaSource.metadata`.
- If the decoded `hdnts` query value contains `exp`, the plugin sets `refresh_policy.expires_at`. It recommends refresh 300 seconds before expiry and on HTTP 401/403. `refresh` verifies the same broadcast and fetches a replacement URL.

## Authentication and supported scope

The first version targets public live broadcasts available without login. Login, adult verification, Naver credentials, private broadcasts, and restricted broadcasts are out of scope. API requests use JSON Accept and Streamlink's default Firefox User-Agent; no cookie or Referer is sent. No media headers are returned for the HLS CDN. VOD, replays, and clips are not supported.

## Streamlink reference and HLS limitation

The reference is Streamlink `master`'s [CHZZK plugin](https://github.com/streamlink/streamlink/blob/a8a66ecc83fc4665423c771e6d976bce4e4dcf65/src/streamlink/plugins/chzzk.py), pinned at `a8a66ecc83fc4665423c771e6d976bce4e4dcf65`. That implementation reads the `hdnts` value from time-machine playback and uses a custom HLS worker to add `__bgda__` to `.m4v` segment URLs.

In bounded checks of two public live broadcasts, the HLS manifests exposed multiple renditions with `.m4v` segments. For one broadcast, the same 1 KiB segment range returned HTTP 206 with and without `__bgda__`, with byte-identical content. A direct segment range request for another broadcast also returned HTTP 206. This implementation therefore passes the manifest to Core unchanged. Those observations cover only the tested broadcasts and requests; they do not guarantee future CDN behavior or every channel. If a segment server requires per-segment URL changes, special headers, cookies, or a proxy, Protocol v1 MediaSource cannot express that behavior, and this plugin does not work around it.

## Development and verification

Requires Go 1.23 or later and Adapter SDK `v0.2.1`. Go caches can be kept under the ignored `.research/` workspace directory.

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

For black-box conformance against the exact Core target ref:

```sh
go run /path/to/core/cmd/adapter-conformance --binary "$PWD/.research/integrated-recorder-adapter-chzzk"
```

A real recording end-to-end test was outside this implementation milestone. Unit tests use `.example.test` URLs and a dummy expiry only.
