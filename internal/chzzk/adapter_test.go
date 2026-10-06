package chzzk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/service/v2/channels/"+syntheticChannel+"/live-detail" {
			t.Errorf("unexpected API path: %s", r.URL.Path)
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
	if d.ID != "chzzk" || len(d.Capabilities) != 4 || d.ConfigurationSchema.Fields == nil {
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
	detail := strings.Replace(string(fixture(t, "live_detail.json")), `"timeMachineActive": false`, `"timeMachineActive": true`, 1)
	t.Run("preferred playback", func(t *testing.T) {
		playback := fixture(t, "live_playback.json")
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/live-playback-json") {
				_, _ = w.Write(playback)
				return
			}
			_, _ = w.Write([]byte(detail))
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
	})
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
	result, err := a.WatchCheck(context.Background(), watchParams(`{"channel":"`+syntheticChannel+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "live" || result.Media != nil || requests.Load() != 1 {
		t.Fatalf("adult watch must not fetch playback: result=%#v requests=%d", result, requests.Load())
	}
	_, err = a.Resolve(context.Background(), resolveParams(`{"channel":"`+syntheticChannel+`"}`))
	assertErrorCode(t, err, "adult_restricted")
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("../../testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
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
