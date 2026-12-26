package chzzk

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/integrated-recorder/adapter-sdk-go/protocol"
)

func TestSession(t *testing.T) {
	ctx := context.Background()
	input := `{"channel":"` + syntheticChannel + `"}`
	secrets := map[string]string{"NID_AUT": "fixture-only-aut", "NID_SES": "fixture-only-ses"}
	for _, test := range []struct{ name, status, login, code string }{
		{"allowed", "ADULT", "true", ""},
		{"expired", "UNKNOWN", "false", "configuration_required"},
		{"age", "NOT_ADULT", "true", "interaction_required"},
		{"missing", "", "true", "malformed_response"},
	} {
		t.Run(test.name, func(t *testing.T) {
			detail := fixtureWithDetail(t, func(m map[string]any) {
				m["adult"] = true
				m["userAdultStatus"] = test.status
				m["timeMachineActive"] = true
			})
			var playback int
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Scheme != "https" || (r.URL.Host != "api.chzzk.naver.com" && r.URL.String() != statusURL) {
					t.Fatal("unexpected destination")
				}
				for k, v := range secrets {
					if c, e := r.Cookie(k); e != nil || c.Value != v {
						t.Fatal("missing session")
					}
				}
				body := string(detail)
				if r.URL.String() == statusURL {
					body = `{"code":200,"content":{"loggedIn":` + test.login + `}}`
				}
				if strings.HasSuffix(r.URL.Path, "/live-playback-json") {
					playback++
					body = `{"code":200,"content":null}`
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			a := newAdapter(apiOrigin, client)
			rp := resolveParams(input)
			rp.Secrets = secrets
			wp := watchParams(input)
			wp.Secrets = secrets
			r, e := a.Resolve(ctx, rp)
			w, we := a.WatchCheck(ctx, wp)
			if test.code != "" {
				assertErrorCode(t, e, test.code)
				assertErrorCode(t, we, test.code)
				if playback != 0 || w.Media != nil || r.Media.ManifestURL != "" {
					t.Fatal("unauthorized playback")
				}
				return
			}
			if e != nil || we != nil || w.Media == nil || w.Media.ManifestURL == "" || w.Media.ManifestURL != r.Media.ManifestURL || playback != 2 {
				t.Fatal("authorized playback failed")
			}
			var resolvedMetadata map[string]json.RawMessage
			var public map[string]any
			if json.Unmarshal(r.Media.Metadata, &resolvedMetadata) != nil || json.Unmarshal(resolvedMetadata[publicMetadataKey], &public) != nil || public["access"] != "age_restricted" {
				t.Fatalf("adult success did not expose broadcast-only access: %#v", resolvedMetadata)
			}
			m, err := a.Metadata(ctx, protocol.MetadataParams{Current: r.Media, Secrets: secrets})
			if err != nil {
				t.Fatal(err)
			}
			f, err := a.Refresh(ctx, protocol.RefreshParams{Current: r.Media})
			if err != nil || f.Media.ManifestURL != r.Media.ManifestURL {
				t.Fatal("refresh failed")
			}
			b, err := json.Marshal([]any{a.Descriptor(), r, w, m, f})
			if err != nil || strings.Contains(string(b), "fixture-only-") || len(f.Media.Headers) != 0 {
				t.Fatal("secret exposure")
			}
			if _, err = a.client(nil, false); err != nil {
				t.Fatal(err)
			}
			if c, _ := a.client(nil, true); c.session != (session{}) {
				t.Fatal("removed session retained")
			}
		})
	}
}

func TestSecretBoundary(t *testing.T) {
	calls := 0
	a := newAdapter(apiOrigin, &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "api.chzzk.naver.com" {
			t.Fatal("redirect followed")
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://cdn.example.invalid/"}}, Body: http.NoBody}, nil
	})})
	for _, bad := range []string{"", "a;b", "a\r\nInjected: test", "a b"} {
		if _, err := a.client(map[string]string{"NID_AUT": bad, "NID_SES": "fixture-only-ses"}, false); err == nil {
			t.Fatal("invalid pair accepted")
		}
	}
	c, err := a.client(map[string]string{"NID_AUT": "fixture-only-aut", "NID_SES": "fixture-only-ses"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"https://cdn.example.invalid/", "http://api.chzzk.naver.com/", apiOrigin + "/"} {
		if _, err = c.getContent(context.Background(), u); err == nil {
			t.Fatal("expected failure")
		}
	}
	if calls != 1 {
		t.Fatal("unexpected request count")
	}
}

func TestExpiredSessionStatusIsActionable(t *testing.T) {
	for name, response := range map[string]*http.Response{
		"http 401": {StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{}`))},
		"API 401":  {StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"code":401,"content":null}`))},
	} {
		t.Run(name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return response, nil })}
			a := newAdapter(apiOrigin, client)
			configured, err := a.client(map[string]string{"NID_AUT": "fixture-only-aut", "NID_SES": "fixture-only-ses"}, false)
			if err != nil {
				t.Fatal(err)
			}
			_, err = configured.getContent(context.Background(), apiOrigin+"/service/v2/channels/"+syntheticChannel+"/live-detail")
			assertErrorCode(t, err, "configuration_required")
		})
	}
}

func TestRecentSessionExpiresAndCanBeReauthenticated(t *testing.T) {
	previousTTL := recentSessionTTL
	recentSessionTTL = 20 * time.Millisecond
	defer func() { recentSessionTTL = previousTTL }()
	a := newAdapter(apiOrigin, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"code":200,"content":null}`))}, nil
	})})
	if _, err := a.client(map[string]string{"NID_AUT": "fixture-only-aut", "NID_SES": "fixture-only-ses"}, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if c, err := a.client(nil, true); err != nil || c.session != (session{}) {
		t.Fatalf("expired in-memory session was retained: %#v, %v", c, err)
	}
	reauthenticated, err := a.client(map[string]string{"NID_AUT": "fixture-renewed-aut", "NID_SES": "fixture-renewed-ses"}, false)
	if err != nil || reauthenticated.session != (session{aut: "fixture-renewed-aut", ses: "fixture-renewed-ses"}) {
		t.Fatalf("renewed session was not accepted: %#v, %v", reauthenticated, err)
	}
}
