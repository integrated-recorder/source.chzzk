package chzzk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/integrated-recorder/adapter-sdk-go/adapter"
	"github.com/integrated-recorder/adapter-sdk-go/protocol"
)

const syntheticChannel = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestDescriptorAndResolveMapHLSSource(t *testing.T) {
	body := fixture(t, "live_detail.json")
	var playbackRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/service/v2/channels/"+syntheticChannel+"/live-detail" {
			t.Errorf("unexpected API path: %s", r.URL.Path)
		}
		if strings.HasSuffix(r.URL.Path, "/live-playback-json") {
			playbackRequests.Add(1)
		}
		if r.Header.Get("Accept") != "application/json" || !strings.Contains(r.Header.Get("User-Agent"), "Firefox/") {
			t.Errorf("expected JSON Accept and Firefox User-Agent")
		}
		_, _ = w.Write(body)
	}))
	defer server.Close()

	a := newAdapter(server.URL, server.Client())
	if err := adapter.Validate(a); err != nil {
		t.Fatalf("descriptor validation failed: %v", err)
	}
	d := a.Descriptor()
	if d.ID != "chzzk" || len(d.Capabilities) != 5 || d.ConfigurationSchema.Fields == nil || len(d.ResourceTypes) != 1 || d.ResourceTypes[0].Type != channelResourceType {
		t.Fatalf("unexpected descriptor: %#v", d)
	}

	result, err := a.Resolve(context.Background(), protocol.ResolveParams{Input: json.RawMessage(`{"channel":"` + syntheticChannel + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	media := result.Media
	if media.Type != "hls" || media.SessionRef != "987654321" || media.ManifestURL != "https://manifest.example.test/live/master.m3u8?hdnts=exp%3D1893456000" {
		t.Fatalf("unexpected media mapping: %#v", media)
	}
	if len(media.Headers) != 0 || media.RefreshPolicy == nil || media.RefreshPolicy.ExpiresAt == nil {
		t.Fatalf("expected direct HLS source with expiry policy, got %#v", media)
	}
	assertNoHistoricalPolicy(t, media)
	if media.RequestPolicy != nil {
		t.Fatalf("normal live source must not receive time-machine transform: %#v", media.RequestPolicy)
	}
	if playbackRequests.Load() != 0 {
		t.Fatalf("time-machine playback endpoint called while timeMachineActive is false")
	}
	if !media.RefreshPolicy.ExpiresAt.Equal(time.Unix(1893456000, 0).UTC()) || media.RefreshPolicy.RefreshBeforeSeconds != 300 || len(media.RefreshPolicy.OnHTTPStatus) != 2 || media.RefreshPolicy.OnHTTPStatus[0] != 401 || media.RefreshPolicy.OnHTTPStatus[1] != 403 {
		t.Fatalf("unexpected refresh policy: %#v", media.RefreshPolicy)
	}
	var refresh refreshReference
	if err := json.Unmarshal(media.Refresh, &refresh); err != nil || refresh.ChannelID != syntheticChannel || refresh.LiveID != "987654321" {
		t.Fatalf("unexpected refresh reference %s: %v", media.Refresh, err)
	}
	var metadata map[string]any
	if err := json.Unmarshal(media.Metadata, &metadata); err != nil {
		t.Fatal(err)
	}
	if metadata["channel_name"] != "Synthetic channel" || metadata["title"] != "Synthetic live title" || metadata["live_category"] != "Synthetic category" || metadata["live_category_value"] != "SYNTHETIC" || metadata["open_date"] != "2024-01-02 03:04:05" {
		t.Fatalf("unexpected source metadata: %#v", metadata)
	}
	public, ok := metadata[publicMetadataKey].(map[string]any)
	if !ok || public["channel_id"] != syntheticChannel || public["channel_name"] != "Synthetic channel" || public["title"] != "Synthetic live title" || public["category"] != "Synthetic category" || public["started_at"] != "2024-01-02T03:04:05+09:00" || public["access"] != "public" {
		t.Fatalf("unexpected public metadata projection: %#v", metadata[publicMetadataKey])
	}
}

func TestPublicMetadataOmitsMissingOptionalValuesAndUsesNamespace(t *testing.T) {
	body := fixtureWithDetail(t, func(content map[string]any) {
		content["liveTitle"] = nil
		content["liveCategory"] = nil
		delete(content, "openDate")
	})
	a := adapterForBody(t, body)
	result, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(result.Media.Metadata, &metadata); err != nil {
		t.Fatal(err)
	}
	var public map[string]json.RawMessage
	if err := json.Unmarshal(metadata[publicMetadataKey], &public); err != nil {
		t.Fatal(err)
	}
	if len(public) != 3 || string(public["channel_id"]) != `"`+syntheticChannel+`"` || string(public["channel_name"]) != `"Synthetic channel"` || string(public["access"]) != `"public"` {
		t.Fatalf("optional nil values were not omitted: %s", metadata[publicMetadataKey])
	}
	if _, ok := metadata["title"]; ok {
		t.Fatal("top-level source metadata must not be treated as the public opt-in namespace")
	}
}

func TestWatchOfflineContentNullAndNonOpen(t *testing.T) {
	for name, body := range map[string]string{
		"null content": `{"code":200,"content":null}`,
		"closed":       strings.Replace(string(fixture(t, "live_detail.json")), `"status": "OPEN"`, `"status": "CLOSED"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			a := adapterForBody(t, []byte(body))
			result, err := a.WatchCheck(context.Background(), watchParams(`{"channel":"`+syntheticChannel+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			if result.State != "offline" || result.Media != nil {
				t.Fatalf("expected offline without media, got %#v", result)
			}
		})
	}
}

func TestMalformedHTTPAndNetworkResponsesAreErrors(t *testing.T) {
	t.Run("malformed JSON", func(t *testing.T) {
		a := adapterForBody(t, []byte(`{"code":200,"content":`))
		_, err := a.WatchCheck(context.Background(), watchParams(`{"channel":"`+syntheticChannel+`"}`))
		assertErrorCode(t, err, "malformed_response")
	})
	t.Run("malformed live fields", func(t *testing.T) {
		body := strings.Replace(string(fixture(t, "live_detail.json")), `"adult": false`, `"adult": "false"`, 1)
		a := adapterForBody(t, []byte(body))
		_, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		assertErrorCode(t, err, "malformed_response")
	})
	t.Run("HTTP failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
		defer server.Close()
		a := newAdapter(server.URL, server.Client())
		_, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		assertErrorCode(t, err, "upstream_error")
	})
	t.Run("network failure", func(t *testing.T) {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("synthetic transport failure") })}
		a := newAdapter("https://api.example.test", client)
		_, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		assertErrorCode(t, err, "upstream_error")
	})
}

func TestInvalidInputsAreRejectedWithoutRequest(t *testing.T) {
	var requests atomic.Int32
	body := fixture(t, "live_detail.json")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write(body)
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	cases := []struct {
		name string
		raw  json.RawMessage
	}{
		{"missing field", json.RawMessage(`{}`)},
		{"invalid id", json.RawMessage(`{"channel":"xyz"}`)},
		{"malformed JSON", json.RawMessage(`{"channel":`)},
		{"wrong host", json.RawMessage(`{"channel":"https://not-chzzk.example/live/` + syntheticChannel + `"}`)},
		{"port", json.RawMessage(`{"channel":"https://chzzk.naver.com:443/live/` + syntheticChannel + `"}`)},
		{"query", json.RawMessage(`{"channel":"https://chzzk.naver.com/live/` + syntheticChannel + `?x=1"}`)},
		{"fragment", json.RawMessage(`{"channel":"https://chzzk.naver.com/live/` + syntheticChannel + `#x"}`)},
		{"unsupported path", json.RawMessage(`{"channel":"https://chzzk.naver.com/video/` + syntheticChannel + `"}`)},
		{"extra field", json.RawMessage(`{"channel":"` + syntheticChannel + `","extra":true}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.Resolve(context.Background(), resolveParamsRaw(tc.raw))
			assertErrorCode(t, err, "invalid_input")
		})
	}
	if requests.Load() != 0 {
		t.Fatalf("invalid input caused %d API requests", requests.Load())
	}
}

func TestCanonicalLiveURLInput(t *testing.T) {
	a := adapterForBody(t, fixture(t, "live_detail.json"))
	_, err := a.Resolve(context.Background(), resolveParams(`{"channel":"https://chzzk.naver.com/live/`+syntheticChannel+`/"}`))
	if err != nil {
		t.Fatal(err)
	}
}

func TestSupportedChannelInputFormsAndDescriptorPattern(t *testing.T) {
	valid := []string{
		"https://chzzk.naver.com/live/" + syntheticChannel,
		"http://m.chzzk.naver.com/live/" + syntheticChannel + "/?share=1",
		"https://m.chzzk.naver.com/" + syntheticChannel,
		"https://chzzk.naver.com/" + syntheticChannel + "/?from=share",
		"https://chzzk.naver.com/" + syntheticChannel + "/videos",
		"https://m.chzzk.naver.com/" + syntheticChannel + "/videos/?videoType=&sortType=LATEST&page=1",
		"https://chzzk.naver.com/" + syntheticChannel + "/videos/?page=10000&sortType=LATEST&videoType=",
	}
	pattern := regexp.MustCompile(NewAdapter().Descriptor().InputSchema.Fields[0].Constraints.Pattern)
	for _, input := range valid {
		if id, err := parseInput(json.RawMessage(`{"channel":"` + input + `"}`)); err != nil || id != syntheticChannel {
			t.Errorf("parseInput(%q) = %q, %v", input, id, err)
		}
		if !pattern.MatchString(input) {
			t.Errorf("descriptor pattern rejected supported input %q", input)
		}
	}
	invalid := []string{
		"https://chzzk.naver.com/videos/" + syntheticChannel,
		"https://chzzk.naver.com/" + syntheticChannel + "/videos/123",
		"https://chzzk.naver.com/" + syntheticChannel + "/videos?videoType=&sortType=LATEST&page=0",
		"https://chzzk.naver.com/" + syntheticChannel + "/videos?videoType=&sortType=LATEST&page=10001",
		"https://chzzk.naver.com/" + syntheticChannel + "/videos?videoType=&sortType=LATEST&page=1&x=1",
		"https://chzzk.naver.com/" + syntheticChannel + "/videos?videoType=&videoType=&sortType=LATEST&page=1",
		"https://chzzk.naver.com/" + syntheticChannel + "/videos?share=1",
		"https://chzzk.naver.com/" + syntheticChannel + "?share=1&x=1",
		"https://chzzk.naver.com@attacker.test/live/" + syntheticChannel,
		"https://chzzk.naver.com:443/live/" + syntheticChannel,
		"https://CHZZK.NAVER.COM/live/" + syntheticChannel,
		"HTTPS://chzzk.naver.com/live/" + syntheticChannel,
		"https://chzzk.naver.com/%2f" + syntheticChannel,
	}
	for _, input := range invalid {
		if _, err := parseInput(json.RawMessage(`{"channel":"` + input + `"}`)); err == nil {
			t.Errorf("parseInput accepted unsafe or ambiguous input %q", input)
		}
		if pattern.MatchString(input) {
			t.Errorf("descriptor pattern accepted unsupported input %q", input)
		}
	}
}

func TestPublicAccessProjectionIsBroadcastScoped(t *testing.T) {
	if publicAccess(nil) != "" || publicAccess(&liveDetail{Status: "CLOSED", Adult: true}) != "" {
		t.Fatal("unknown or offline broadcast access must be omitted")
	}
	if publicAccess(&liveDetail{Status: "OPEN"}) != "public" || publicAccess(&liveDetail{Status: "OPEN", Adult: true}) != "age_restricted" {
		t.Fatal("open broadcast access projection is incorrect")
	}
}

func TestMissingPlaybackAndUnsupportedMedia(t *testing.T) {
	t.Run("missing source", func(t *testing.T) {
		body := fixtureWithDetail(t, func(content map[string]any) {
			content["livePlaybackJson"] = nil
		})
		a := adapterForBody(t, body)
		_, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		assertErrorCode(t, err, "playback_unavailable")
	})
	t.Run("unsupported media protocol", func(t *testing.T) {
		body := fixtureWithDetail(t, func(content map[string]any) {
			var playback map[string]any
			if err := json.Unmarshal([]byte(content["livePlaybackJson"].(string)), &playback); err != nil {
				t.Fatal(err)
			}
			entry := playback["media"].([]any)[0].(map[string]any)
			entry["mediaId"], entry["protocol"] = "DASH", "DASH"
			encoded, err := json.Marshal(playback)
			if err != nil {
				t.Fatal(err)
			}
			content["livePlaybackJson"] = string(encoded)
		})
		a := adapterForBody(t, body)
		_, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		assertErrorCode(t, err, "unsupported_media_protocol")
	})
}

func TestMetadataTitleAndKSTStartedAt(t *testing.T) {
	a := adapterForBody(t, fixture(t, "live_detail.json"))
	watch, err := a.WatchCheck(context.Background(), watchParams(`{"channel":"`+syntheticChannel+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	wantStarted := time.Date(2024, 1, 2, 3, 4, 5, 0, time.FixedZone("KST", 9*60*60))
	if watch.StartedAt == nil || !watch.StartedAt.Equal(wantStarted) || watch.SessionRef != "987654321" || watch.Title != "Synthetic live title" || watch.Media == nil {
		t.Fatalf("unexpected watch result: %#v", watch)
	}
	result, err := a.Metadata(context.Background(), protocol.MetadataParams{Current: *watch.Media})
	if err != nil {
		t.Fatal(err)
	}
	if result.Metadata.Title == nil || *result.Metadata.Title != "Synthetic live title" || result.Metadata.Description != nil {
		t.Fatalf("unexpected metadata result: %#v", result)
	}
}

func TestTimeMachinePlaybackPreferredAndNullFallsBack(t *testing.T) {
	detail := string(fixture(t, "live_detail_time_machine.json"))
	t.Run("preferred playback", func(t *testing.T) {
		playback := fixture(t, "live_playback.json")
		var detailCalls, playbackCalls, unexpectedCalls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/service/v2/channels/" + syntheticChannel + "/live-detail":
				detailCalls.Add(1)
				if r.Header.Get("Cookie") != "" {
					t.Errorf("unexpected detail authentication cookie")
				}
				_, _ = w.Write([]byte(detail))
			case "/service/v1/channels/" + syntheticChannel + "/live-playback-json":
				playbackCalls.Add(1)
				if r.Header.Get("Cookie") != "" {
					t.Errorf("unexpected playback authentication cookie")
				}
				_, _ = w.Write(playback)
			default:
				unexpectedCalls.Add(1)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		a := newAdapter(server.URL, server.Client())
		result, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Media.ManifestURL, "playback.example.test") {
			t.Fatalf("time-machine playback not selected: %s", result.Media.ManifestURL)
		}
		if result.Media.SessionRef != "987654321" || detailCalls.Load() != 1 || playbackCalls.Load() != 1 || unexpectedCalls.Load() != 0 {
			t.Fatalf("unexpected time-machine resolution calls/session: detail=%d playback=%d other=%d media=%#v", detailCalls.Load(), playbackCalls.Load(), unexpectedCalls.Load(), result.Media)
		}
		assertTimeMachineMediaPolicy(t, result.Media)
	})
	t.Run("null playback falls back to detail", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/live-playback-json") {
				_, _ = io.WriteString(w, `{"code":200,"content":{"playbackJson":null}}`)
				return
			}
			_, _ = io.WriteString(w, detail)
		}))
		defer server.Close()
		a := newAdapter(server.URL, server.Client())
		result, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Media.ManifestURL, "manifest.example.test") {
			t.Fatalf("live-detail fallback not selected: %s", result.Media.ManifestURL)
		}
		assertNoHistoricalPolicy(t, result.Media)
		if result.Media.RequestPolicy != nil {
			t.Fatalf("fallback source must not receive time-machine transform: %#v", result.Media.RequestPolicy)
		}
	})
	t.Run("failed endpoint falls back to detail", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/live-playback-json") {
				http.Error(w, "synthetic failure", http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, detail)
		}))
		defer server.Close()
		a := newAdapter(server.URL, server.Client())
		result, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Media.ManifestURL, "manifest.example.test") {
			t.Fatalf("live-detail fallback not selected: %s", result.Media.ManifestURL)
		}
		assertNoHistoricalPolicy(t, result.Media)
		if result.Media.RequestPolicy != nil {
			t.Fatalf("fallback source must not receive time-machine transform: %#v", result.Media.RequestPolicy)
		}
	})
	t.Run("malformed endpoint response falls back to detail", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/live-playback-json") {
				_, _ = io.WriteString(w, `{"code":200,"content":{"playbackJson":`)
				return
			}
			_, _ = io.WriteString(w, detail)
		}))
		defer server.Close()
		a := newAdapter(server.URL, server.Client())
		result, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Media.ManifestURL, "manifest.example.test") {
			t.Fatalf("live-detail fallback not selected: %s", result.Media.ManifestURL)
		}
		assertNoHistoricalPolicy(t, result.Media)
		if result.Media.RequestPolicy != nil {
			t.Fatalf("fallback source must not receive time-machine transform: %#v", result.Media.RequestPolicy)
		}
	})
	t.Run("unsupported endpoint media falls back to detail", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/live-playback-json") {
				_, _ = io.WriteString(w, `{"code":200,"content":{"playbackJson":"{\"media\":[{\"mediaId\":\"DASH\",\"protocol\":\"DASH\",\"path\":\"https://playback.example.test/live/manifest.mpd\"}]}"}}`)
				return
			}
			_, _ = io.WriteString(w, detail)
		}))
		defer server.Close()
		a := newAdapter(server.URL, server.Client())
		result, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Media.ManifestURL, "manifest.example.test") {
			t.Fatalf("live-detail fallback not selected: %s", result.Media.ManifestURL)
		}
		assertNoHistoricalPolicy(t, result.Media)
		if result.Media.RequestPolicy != nil {
			t.Fatalf("fallback source must not receive time-machine transform: %#v", result.Media.RequestPolicy)
		}
	})
}

func TestManifestAvailabilityDoesNotInferWindowFromPlaylistSize(t *testing.T) {
	detail := fixture(t, "live_detail_time_machine.json")
	playbackJSON := string(fixture(t, "live_playback.json"))
	for _, segmentCount := range []int{15, 300, 1800} {
		t.Run("segments-"+strconv.Itoa(segmentCount), func(t *testing.T) {
			manifest := "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-MEDIA-SEQUENCE:1\n" +
				strings.Repeat("#EXTINF:2,\nsegment.m4v\n", segmentCount) + "#EXT-X-ENDLIST\n"
			var manifestRequests atomic.Int32
			var server *httptest.Server
			server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/service/v2/channels/" + syntheticChannel + "/live-detail":
					_, _ = w.Write(detail)
				case "/service/v1/channels/" + syntheticChannel + "/live-playback-json":
					playback := strings.Replace(playbackJSON,
						"https://playback.example.test/live/timemachine.m3u8",
						server.URL+"/live/historical.m3u8", 1)
					_, _ = io.WriteString(w, playback)
				case "/live/historical.m3u8":
					manifestRequests.Add(1)
					_, _ = io.WriteString(w, manifest)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			result, err := newAdapter(server.URL, server.Client()).Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			assertTimeMachineMediaPolicy(t, result.Media)
			if manifestRequests.Load() != 0 {
				t.Fatalf("plugin fetched HLS playlist %d times; Core owns playlist observation", manifestRequests.Load())
			}
		})
	}
}

func TestTimeMachineRefreshUpdatesSourceButKeepsBroadcastSession(t *testing.T) {
	detail := fixtureWithDetail(t, func(content map[string]any) {
		content["timeMachineActive"] = true
	})
	firstPlayback := fixture(t, "live_playback.json")
	secondPlayback := []byte(strings.ReplaceAll(string(firstPlayback), "playback.example.test", "refreshed.example.test"))
	secondPlayback = []byte(strings.ReplaceAll(string(secondPlayback), "1893456000", "1893457000"))
	var detailCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/live-playback-json") {
			if detailCalls.Load() == 1 {
				_, _ = w.Write(firstPlayback)
				return
			}
			_, _ = w.Write(secondPlayback)
			return
		}
		detailCalls.Add(1)
		_, _ = w.Write(detail)
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	resolved, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := a.Refresh(context.Background(), protocol.RefreshParams{Current: resolved.Media})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Media.SessionRef != resolved.Media.SessionRef || refreshed.Media.SessionRef != "987654321" {
		t.Fatalf("refresh changed broadcast session: old=%q new=%q", resolved.Media.SessionRef, refreshed.Media.SessionRef)
	}
	if !strings.Contains(refreshed.Media.ManifestURL, "refreshed.example.test") || !strings.Contains(refreshed.Media.ManifestURL, "1893457000") {
		t.Fatalf("refresh did not replace signed source URL: %s", refreshed.Media.ManifestURL)
	}
	wantExpiry := time.Unix(1893457000, 0).UTC()
	if refreshed.Media.RefreshPolicy == nil || refreshed.Media.RefreshPolicy.ExpiresAt == nil || !refreshed.Media.RefreshPolicy.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("refresh did not update expiry: %#v", refreshed.Media.RefreshPolicy)
	}
	assertTimeMachineMediaPolicy(t, refreshed.Media)
}

func TestTimeMachineRefreshCanDropHistoricalCapability(t *testing.T) {
	timeMachineDetail := fixture(t, "live_detail_time_machine.json")
	liveDetail := fixture(t, "live_detail.json")
	playback := fixture(t, "live_playback.json")
	var detailCalls, playbackCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/service/v2/channels/" + syntheticChannel + "/live-detail":
			if detailCalls.Add(1) == 1 {
				_, _ = w.Write(timeMachineDetail)
			} else {
				_, _ = w.Write(liveDetail)
			}
		case "/service/v1/channels/" + syntheticChannel + "/live-playback-json":
			playbackCalls.Add(1)
			_, _ = w.Write(playback)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	resolved, err := a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	assertTimeMachineMediaPolicy(t, resolved.Media)

	refreshed, err := a.Refresh(context.Background(), protocol.RefreshParams{Current: resolved.Media})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Media.SessionRef != resolved.Media.SessionRef || refreshed.Media.SessionRef != "987654321" {
		t.Fatalf("refresh changed broadcast session: old=%q new=%q", resolved.Media.SessionRef, refreshed.Media.SessionRef)
	}
	if !strings.Contains(refreshed.Media.ManifestURL, "manifest.example.test") || refreshed.Media.HistoricalAvailability != nil || refreshed.Media.RequestPolicy != nil {
		t.Fatalf("refresh did not drop unavailable historical source: %#v", refreshed.Media)
	}
	if detailCalls.Load() != 2 || playbackCalls.Load() != 1 {
		t.Fatalf("unexpected refresh requests: detail=%d playback=%d", detailCalls.Load(), playbackCalls.Load())
	}
}

func TestWatchBroadcastReplacementGetsNewSession(t *testing.T) {
	liveA := fixture(t, "live_detail.json")
	offline := []byte(`{"code":200,"content":null}`)
	liveB := []byte(strings.Replace(string(liveA), `"liveId": 987654321`, `"liveId": 987654322`, 1))
	var call atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch call.Add(1) {
		case 1:
			_, _ = w.Write(liveA)
		case 2:
			_, _ = w.Write(offline)
		default:
			_, _ = w.Write(liveB)
		}
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	watch := func() protocol.WatchCheckResult {
		t.Helper()
		result, err := a.WatchCheck(context.Background(), watchParams(`{"channel":"`+syntheticChannel+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := watch()
	closed := watch()
	second := watch()
	if first.State != "live" || first.SessionRef != "987654321" || closed.State != "offline" || second.State != "live" || second.SessionRef != "987654322" || first.SessionRef == second.SessionRef {
		t.Fatalf("unexpected broadcast transition: first=%#v offline=%#v second=%#v", first, closed, second)
	}
}

func TestRefreshReplacementAndBroadcastGuard(t *testing.T) {
	initial := adapterForBody(t, fixture(t, "live_detail.json"))
	resolved, err := initial.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(fixture(t, "live_detail.json")), "manifest.example.test", "new-manifest.example.test", 1)
	t.Run("same broadcast replacement", func(t *testing.T) {
		a := adapterForBody(t, []byte(updated))
		result, err := a.Refresh(context.Background(), protocol.RefreshParams{Current: resolved.Media})
		if err != nil {
			t.Fatal(err)
		}
		if result.Media.SessionRef != resolved.Media.SessionRef || !strings.Contains(result.Media.ManifestURL, "new-manifest.example.test") {
			t.Fatalf("unexpected refreshed media: %#v", result.Media)
		}
	})
	t.Run("changed broadcast rejected", func(t *testing.T) {
		changed := strings.Replace(updated, `"liveId": 987654321`, `"liveId": 987654322`, 1)
		a := adapterForBody(t, []byte(changed))
		_, err := a.Refresh(context.Background(), protocol.RefreshParams{Current: resolved.Media})
		assertErrorCode(t, err, "broadcast_changed")
	})
	t.Run("metadata changed broadcast rejected", func(t *testing.T) {
		changed := strings.Replace(updated, `"liveId": 987654321`, `"liveId": 987654322`, 1)
		a := adapterForBody(t, []byte(changed))
		_, err := a.Metadata(context.Background(), protocol.MetadataParams{Current: resolved.Media})
		assertErrorCode(t, err, "broadcast_changed")
	})
}

func TestAdultBroadcastDoesNotRequestPlayback(t *testing.T) {
	body := strings.Replace(string(fixture(t, "live_detail.json")), `"adult": false`, `"adult": true`, 1)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	_, err := a.WatchCheck(context.Background(), watchParams(`{"channel":"`+syntheticChannel+`"}`))
	assertErrorCode(t, err, "authentication_required")
	_, err = a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
	assertErrorCode(t, err, "authentication_required")
	if requests.Load() != 2 {
		t.Fatal("unexpected playback call")
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("../../testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertNoHistoricalPolicy(t *testing.T, media protocol.MediaSource) {
	t.Helper()
	if media.HistoricalAvailability != nil {
		t.Fatalf("historical availability must be absent without a usable time-machine source: %#v", media.HistoricalAvailability)
	}
}

func assertTimeMachineMediaPolicy(t *testing.T, media protocol.MediaSource) {
	t.Helper()
	availability := media.HistoricalAvailability
	if availability == nil {
		t.Fatal("time-machine source lacks manifest-driven historical availability")
	}
	if availability.Mode != protocol.HistoricalModeManifest || availability.HistoricalManifestURL != media.ManifestURL || availability.WindowSeconds != 0 || len(availability.SequenceRanges) != 0 || len(availability.TimeRanges) != 0 {
		t.Fatalf("unexpected manifest-driven historical availability: %#v", availability)
	}
	if err := availability.Validate(); err != nil {
		t.Fatalf("SDK rejected emitted historical availability: %v", err)
	}
	if media.RequestPolicy == nil || media.RequestPolicy.URLTransform == nil {
		t.Fatalf("time-machine source lacks typed URL transform: %#v", media.RequestPolicy)
	}
	if err := media.RequestPolicy.URLTransform.Validate(); err != nil {
		t.Fatalf("SDK rejected emitted URL transform: %v", err)
	}
	policy := media.RequestPolicy.URLTransform
	if len(policy.AllowedOrigins) != 0 || len(policy.Rules) != 1 {
		t.Fatalf("unexpected URL transform policy: %#v", policy)
	}
	rule := policy.Rules[0]
	if len(rule.Scopes) != 1 || rule.Scopes[0] != protocol.RequestScopeMedia || rule.PathSuffix != nil || len(rule.QueryParameters) != 1 || rule.QueryParameters[0] != (protocol.QueryParameterPropagation{From: "hdnts", To: "__bgda__"}) {
		t.Fatalf("unexpected time-machine URL transform rule: %#v", rule)
	}
	encoded, err := json.Marshal(media)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	var requestPolicy struct {
		URLTransform json.RawMessage `json:"url_transform"`
	}
	if err := json.Unmarshal(wire["request_policy"], &requestPolicy); err != nil || len(requestPolicy.URLTransform) == 0 {
		t.Fatalf("typed URL transform missing from wire JSON: %s (%v)", encoded, err)
	}
	var historical protocol.HistoricalAvailability
	if err := json.Unmarshal(wire["historical_availability"], &historical); err != nil || historical.Mode != protocol.HistoricalModeManifest || historical.HistoricalManifestURL != media.ManifestURL {
		t.Fatalf("typed manifest availability missing from wire JSON: %s (%v)", encoded, err)
	}
}

func fixtureWithDetail(t *testing.T, mutate func(map[string]any)) []byte {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(fixture(t, "live_detail.json"), &document); err != nil {
		t.Fatal(err)
	}
	content := document["content"].(map[string]any)
	mutate(content)
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func adapterForBody(t *testing.T, body []byte) *Adapter {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	t.Cleanup(server.Close)
	return newAdapter(server.URL, server.Client())
}

func resolveParams(raw string) protocol.ResolveParams {
	return resolveParamsRaw(json.RawMessage(raw))
}

func resolveParamsRaw(raw json.RawMessage) protocol.ResolveParams {
	return protocol.ResolveParams{Input: raw}
}
func watchParams(raw string) protocol.WatchCheckParams {
	return protocol.WatchCheckParams{Input: json.RawMessage(raw)}
}

func assertErrorCode(t *testing.T, err error, want string) {
	t.Helper()
	var op *adapter.OperationError
	if !errors.As(err, &op) || op.Code != want {
		t.Fatalf("expected adapter error %q, got %v", want, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }
