# Integrated Recorder CHZZK Source Plugin

**Status: Experimental** · [Official releases](https://github.com/integrated-recorder/source.chzzk/releases)

Release tags build Linux amd64 and arm64 executables with the tag's version in the adapter descriptor. Local builds report `0.1.1-dev`.

A standalone Go Source Plugin that resolves public and authorized CHZZK live broadcasts to an Integrated Recorder Adapter Protocol v1 `hls` MediaSource. It provides live discovery, status checks, playback source resolution, title metadata refresh, and source refresh.

## Role and responsibility boundary

The plugin queries CHZZK APIs for the current broadcast and its HLS master manifest URL, then returns the broadcast identity and platform metadata. Core owns HLS master/playlist parsing, rendition selection, segment downloads and retries, recording lifecycle, archive, ordinal/gap/integrity handling, historical acquisition/recovery, and VOD. The plugin does not save media segments or act as a proxy recorder, and Core does not need CHZZK-specific acquisition logic.

## Input and capabilities

The only input field is `channel`. It accepts a 32-character hexadecimal channel ID, `/live/{id}`, the channel home `/{id}`, or its video-list page `/{id}/videos`. Both `chzzk.naver.com` and `m.chzzk.naver.com` are accepted over HTTP or HTTPS. A single `share=1` or `from=share` query is accepted on live and home URLs. Video-list queries may contain only `videoType=`, `sortType=LATEST`, and `page=1` through `page=10000`, each exactly once. Fragments, non-default ports, user information, encoded paths, unknown parameters, and individual video URLs are rejected. The plugin extracts only the channel ID and never fetches the supplied URL or follows redirects.

```json
{"channel":"YOUR_32_HEX_CHANNEL_ID"}
```

```json
{"channel":"https://chzzk.naver.com/live/YOUR_32_HEX_CHANNEL_ID"}
```

```json
{"channel":"https://m.chzzk.naver.com/YOUR_32_HEX_CHANNEL_ID/videos?videoType=&sortType=LATEST&page=1"}
```

Optional secret settings are `NID_AUT` and `NID_SES`. Declared capabilities are `resolve`, `watch`, `metadata`, `refresh`, and `resource_browse`. Resource browsing exposes a bounded anonymous sample from CHZZK's public `/service/v1/lives?size=N` listing, capped at 20 broadcasts per call. Search is a case-insensitive local substring match over channel name and live title within that same sample. No search query is sent to CHZZK, no cursor is advertised, and age-restricted or unknown-age entries are omitted. Resource entries contain only a normalized channel ID and a sanitized display name. When Core supplies a `channel` resource to Resolve or Watch, its ID must match the parsed channel input. Manual ID and URL inputs remain supported. A broadcast session is identified by CHZZK's broadcast-specific `liveId`, not by the channel ID.

## CHZZK flow

- `watch.check` and `resolve` query `live-detail`. A valid `content:null` or `status != OPEN` means offline. HTTP, network, and malformed-response failures are errors, never offline.
- Adult streams require an authenticated live-detail response with userAdultStatus=ADULT and available playback.
- When `timeMachineActive` is true, the plugin requests the alternate time-machine playback source. If the response contains a valid HLS source, the plugin uses its URL for both normal `manifest_url` and `historical_manifest_url`, then declares `historical_availability.mode=manifest`. Using the same URL for both purposes is intentional. Core observes historical coordinates advertised by that manifest.
- If the time-machine playback API fails, returns malformed/null data, or has no valid HLS source, the plugin falls back to `live-detail` playback. It declares no historical capability or historical-only request transform in that case. The plugin does not infer past extent or entitlement from `timeMachineActive` alone.
- Only an entry with both `mediaId == "HLS"` and `protocol == "HLS"` is supported. The original absolute HTTPS `path` is passed unchanged as `manifest_url`; the adapter does not fetch or parse the manifest.
- `openDate` is parsed in Korea Standard Time (+09:00) and returned as watch `started_at`. An absent or invalid date is omitted. The broadcast `liveId` becomes `session_ref`.
- `metadata` rechecks that the same `liveId` is still live and returns only the current title through the Protocol v1 metadata timeline. Category, category value, channel name, and the original open date remain in opaque `MediaSource.metadata`.
- `MediaSource.metadata` includes the explicit `integrated_recorder_public_v1` object for Core consumers. Its public fields are `channel_id` and `channel_name`, plus `title`, `category`, and `started_at` when present. `access` is `public` or `age_restricted` after the live-detail response is authorized. This value describes the broadcast, never an account or profile. `started_at` is RFC3339 with the CHZZK open date interpreted in Korea Standard Time. Missing optional values are omitted. Legacy top-level opaque metadata fields are not part of this opt-in contract. This projection contains no cookies, signed URLs, or refresh data.
- If the decoded `hdnts` query value contains `exp`, the plugin sets `refresh_policy.expires_at`. It recommends refresh 300 seconds before expiry and on HTTP 401/403. `refresh` verifies the same `liveId` and queries playback again to refresh the manifest URL, historical declaration, transform, and expiry. Refresh returns an error if the broadcast ended or changed; a later watch/resolve identifies offline state or a new `liveId` session.

## DVR/time-machine status

The plugin does not hardcode a window length, sequence range, or time range. It declares manifest-mode capability only when `timeMachineActive` is true and the time-machine playback API returns a valid HLS source. The current session's manifest contents determine the actual extent; if anonymous playback is denied, the plugin declares no historical capability. The plugin does not download the manifest or determine its extent; Core observes recoverable coordinates from its contents. Historical capability may disappear from a later resolve/refresh result if the playback source is no longer available.

The authenticated 30-minute rewind log in [Streamlink PR #6652](https://github.com/streamlink/streamlink/pull/6652) shows that a time-machine HLS playlist can advertise earlier sequences. It does not establish historical coverage or duration for anonymous sessions.

The Streamlink reference copies the selected time-machine source's `hdnts` query value to `__bgda__` for `.m4v` media requests. The plugin declares this behavior with the Core SDK's typed media-scope URL transform. The scope cannot test the URL path, so the transform may apply to every media URL from the selected source. It does not apply to manifest, variant, init, or key requests. The plugin does not rewrite `.ts` suffixes.

## Authentication and supported scope

Use only your own authorized session. In CHZZK settings on a trusted HTTPS installation, enter the two secret values separately and save together. Leave both blank for anonymous public streams. This is an installation-wide account shared by recording and watch users. Avoid shared or untrusted installations. Only Naver API requests receive cookies. Redirects are blocked. No credentials are added to CDN requests.

Core 0.2.1 may display generic errors. Authentication required means sign in, configuration required means replace both missing, invalid or expired values, interaction required means complete age verification on Naver. Offline means the broadcast ended or is not live. Resume paused watches after correction. Clear both settings to disconnect. Protocol v1 refresh reuses the most recent configuration in plugin memory for up to two minutes after each delivery. After process restart refresh may require a new metadata poll. Revoke the session at Naver for immediate invalidation.

## Streamlink reference and HLS behavior

The reference is Streamlink's [CHZZK plugin](https://github.com/streamlink/streamlink/blob/a8a66ecc83fc4665423c771e6d976bce4e4dcf65/src/streamlink/plugins/chzzk.py), pinned at `a8a66ecc83fc4665423c771e6d976bce4e4dcf65`. It copies `hdnts` to `.m4v` media URLs when `__bgda__` is absent. Core's URL transform is scoped by request class and has no path condition, so this plugin declares a bounded query copy for all media requests from the selected time-machine source. No evidence supports a `.ts` to `.m4v` rewrite.

Bounded checks of two public live broadcasts found multiple HLS renditions with `.m4v` segments. For one broadcast, the same 1 KiB segment range returned HTTP 206 with and without `__bgda__`, with byte-identical content. These checks cover only current live requests. A real historical DVR fetch and Core automatic-recovery end-to-end test remain unverified. Core fetches manifests and media bytes directly; the plugin is not a proxy or downloader.

## Development and verification

Requires Go 1.23 or later and Adapter SDK `v0.4.0`. Go caches can be kept under the ignored `.research/` workspace directory.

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

Core's manifest-mode automatic recovery was tested with a synthetic media source, covering the scheduler, a sliding manifest, stored-byte/claim retention, and timeline ordinals. A recording/DVR smoke test connecting this plugin executable to a public CHZZK broadcast remains unverified because CHZZK API DNS was unavailable. Unit tests use `.example.test` URLs and synthetic tokens/expiry only.

## License

This project is distributed under the GNU Affero General Public License v3.0 (AGPL-3.0). See [LICENSE](LICENSE).
