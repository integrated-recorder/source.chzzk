package chzzk

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/integrated-recorder/adapter-sdk-go/adapter"
	"github.com/integrated-recorder/adapter-sdk-go/protocol"
)

func TestPublicResourcesUseBoundedAnonymousSample(t *testing.T) {
	fixture := fixture(t, "public_live_list.json")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/service/v1/lives" || r.URL.Query().Get("size") != "20" {
			t.Errorf("unexpected public list request %s %s", r.Method, r.URL.String())
		}
		if r.Header.Get("Cookie") != "" {
			t.Error("public list request transferred a cookie")
		}
		_, _ = w.Write(fixture)
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	if err := adapter.Validate(a); err != nil {
		t.Fatalf("descriptor validation failed: %v", err)
	}
	page, err := a.ListResources(context.Background(), protocol.ResourceListParams{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 || page.NextCursor != "" {
		t.Fatalf("unexpected bounded public page: %#v", page)
	}
	if page.Items[0].Type != channelResourceType || page.Items[0].ID != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || page.Items[0].DisplayName != "Synthetic Alpha — Synthetic alpha stream" {
		t.Fatalf("unexpected resource projection: %#v", page.Items[0])
	}
	for _, item := range page.Items {
		if item.Attributes != nil || item.Parent != nil {
			t.Fatalf("resource exposed unsupported fields: %#v", item)
		}
	}
	encoded, err := json.Marshal(page)
	if err != nil || strings.Contains(string(encoded), "liveImageUrl") || strings.Contains(string(encoded), "example.test") || strings.Contains(string(encoded), `"adult"`) {
		t.Fatalf("resource page leaked listing metadata: %s (%v)", encoded, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("unexpected listing request count %d", calls.Load())
	}
}

func TestPublicResourceSearchIsLocalAndHonorsLimit(t *testing.T) {
	fixture := fixture(t, "public_live_list.json")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/service/v1/lives" || r.URL.RawQuery != "size=20" {
			t.Errorf("search was sent to upstream or changed sample size: %s", r.URL.String())
		}
		_, _ = w.Write(fixture)
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	page, err := a.SearchResources(context.Background(), protocol.ResourceSearchParams{Query: "bEtA sHoW", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "cccccccccccccccccccccccccccccccc" || page.Items[0].DisplayName != "Synthetic Beta — Synthetic Beta Show" {
		t.Fatalf("unexpected local search result: %#v", page)
	}
	adultSearch, err := a.SearchResources(context.Background(), protocol.ResourceSearchParams{Query: "adult", Limit: 20})
	if err != nil || len(adultSearch.Items) != 0 {
		t.Fatalf("adult or unknown-access item entered search result: %#v, %v", adultSearch, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("local search made unexpected upstream requests: %d", calls.Load())
	}
}

func TestResourceBrowseRejectsUnsupportedScopeAndCursor(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"code":200,"content":{"data":[]}}`)
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	for _, tc := range []struct {
		name string
		list protocol.ResourceListParams
	}{
		{"nested", protocol.ResourceListParams{Parent: &protocol.ResourceRef{Type: channelResourceType, ID: syntheticChannel}}},
		{"unsupported type", protocol.ResourceListParams{ResourceType: "video"}},
		{"cursor", protocol.ResourceListParams{ResourceType: channelResourceType, Cursor: "next"}},
		{"negative limit", protocol.ResourceListParams{Limit: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.ListResources(context.Background(), tc.list)
			assertErrorCode(t, err, "invalid_input")
		})
	}
	_, err := a.SearchResources(context.Background(), protocol.ResourceSearchParams{ResourceType: "video", Query: "alpha"})
	assertErrorCode(t, err, "invalid_input")
	_, err = a.SearchResources(context.Background(), protocol.ResourceSearchParams{Parent: &protocol.ResourceRef{Type: channelResourceType, ID: syntheticChannel}, Query: "alpha"})
	assertErrorCode(t, err, "invalid_input")
	_, err = a.SearchResources(context.Background(), protocol.ResourceSearchParams{Query: strings.Repeat("x", 1025)})
	assertErrorCode(t, err, "invalid_input")
	if calls.Load() != 0 {
		t.Fatalf("invalid browse requests made %d upstream calls", calls.Load())
	}
}

func TestResourceBrowseRedirectIsNotFollowed(t *testing.T) {
	calls := 0
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { calls++; return http.ErrUseLastResponse }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://outside.example.test/")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	// newAdapter overwrites redirects to always return the first response.
	a := newAdapter(server.URL, client)
	_, err := a.ListResources(context.Background(), protocol.ResourceListParams{ResourceType: channelResourceType, Limit: 20})
	assertErrorCode(t, err, "upstream_error")
	if calls != 0 {
		t.Fatalf("redirect callback was invoked %d times", calls)
	}
}

func TestResourceReferenceMustMatchInputForResolveAndWatch(t *testing.T) {
	var calls atomic.Int32
	body := fixture(t, "live_detail.json")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write(body)
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	resource := &protocol.ResourceRef{Type: channelResourceType, ID: syntheticChannel}
	if _, err := a.Resolve(context.Background(), protocol.ResolveParams{Input: json.RawMessage(`{"channel":"` + syntheticChannel + `"}`), Resource: resource}); err != nil {
		t.Fatalf("matching resource resolve failed: %v", err)
	}
	if _, err := a.WatchCheck(context.Background(), protocol.WatchCheckParams{Input: json.RawMessage(`{"channel":"https://m.chzzk.naver.com/` + syntheticChannel + `"}`), Resource: resource}); err != nil {
		t.Fatalf("matching resource watch failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("matching resource should make two API calls, got %d", calls.Load())
	}
	for _, bad := range []*protocol.ResourceRef{
		{Type: "video", ID: syntheticChannel},
		{Type: channelResourceType, ID: strings.Repeat("b", 32)},
		{Type: channelResourceType, ID: syntheticChannel, Parent: &protocol.ResourceRef{Type: channelResourceType, ID: syntheticChannel}},
	} {
		_, err := a.Resolve(context.Background(), protocol.ResolveParams{Input: json.RawMessage(`{"channel":"` + syntheticChannel + `"}`), Resource: bad})
		assertErrorCode(t, err, "invalid_input")
		_, err = a.WatchCheck(context.Background(), protocol.WatchCheckParams{Input: json.RawMessage(`{"channel":"` + syntheticChannel + `"}`), Resource: bad})
		assertErrorCode(t, err, "invalid_input")
	}
	if calls.Load() != 2 {
		t.Fatalf("mismatched resources caused API requests: %d", calls.Load()-2)
	}
}

func TestResourceListAndSearchWorkOverSDKIPC(t *testing.T) {
	fixture := fixture(t, "public_live_list.json")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/service/v1/lives" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(fixture)
	}))
	defer server.Close()
	a := newAdapter(server.URL, server.Client())
	input := strings.Join([]string{
		`{"protocol_version":1,"id":"1","method":"describe","params":{}}`,
		`{"protocol_version":1,"id":"2","method":"resource.list","params":{"resource_type":"channel","limit":2}}`,
		`{"protocol_version":1,"id":"3","method":"resource.search","params":{"resource_type":"channel","query":"beta","limit":1}}`,
	}, "\n") + "\n"
	var output bytes.Buffer
	if err := adapter.ServeIO(context.Background(), a, strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("SDK wrote %d response frames: %q", len(lines), output.String())
	}
	var descriptor protocol.Descriptor
	if err := json.Unmarshal(resultLine(t, lines[0]), &descriptor); err != nil {
		t.Fatal(err)
	}
	if !containsCapabilityForTest(descriptor.Capabilities, protocol.CapabilityResourceBrowse) || len(descriptor.ResourceTypes) != 1 || descriptor.ResourceTypes[0].Type != channelResourceType {
		t.Fatalf("resource browse was not declared: %#v", descriptor)
	}
	var list protocol.ResourcePage
	if err := json.Unmarshal(resultLine(t, lines[1]), &list); err != nil || len(list.Items) != 2 {
		t.Fatalf("invalid resource.list response %#v, %v", list, err)
	}
	var search protocol.ResourcePage
	if err := json.Unmarshal(resultLine(t, lines[2]), &search); err != nil || len(search.Items) != 1 || search.Items[0].ID != "cccccccccccccccccccccccccccccccc" {
		t.Fatalf("invalid resource.search response %#v, %v", search, err)
	}
}

func resultLine(t *testing.T, line string) json.RawMessage {
	t.Helper()
	var response struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &response); err != nil {
		t.Fatal(err)
	}
	if response.Error != nil {
		t.Fatalf("SDK response error %s", response.Error.Code)
	}
	return response.Result
}

func containsCapabilityForTest(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
