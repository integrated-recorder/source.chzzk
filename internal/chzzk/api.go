package chzzk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/integrated-recorder/adapter-sdk-go/adapter"
	"github.com/integrated-recorder/adapter-sdk-go/protocol"
)

const (
	maxResponseBytes = 4 << 20
	firefoxUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:157.0) Gecko/20100101 Firefox/157.0"
)

var (
	decimalIDPattern = regexp.MustCompile(`^[0-9]+$`)
	expiryPattern    = regexp.MustCompile(`(?:^|[~&])exp=([0-9]+)(?:$|[~&])`)
)

type apiClient struct {
	session    session
	baseURL    string
	httpClient *http.Client
}

type liveDetail struct {
	LiveID            string
	Status            string
	Title             *string
	Category          *string
	CategoryValue     *string
	Adult             bool
	UserAdultStatus   string
	ChannelName       string
	TimeMachineActive bool
	OpenDate          *string
	LivePlaybackJSON  json.RawMessage
}

type playbackDocument struct {
	Media []playbackEntry
}

type playbackEntry struct {
	MediaID  string `json:"mediaId"`
	Protocol string `json:"protocol"`
	Path     string `json:"path"`
}

type refreshReference struct {
	ChannelID string `json:"channel_id"`
	LiveID    string `json:"live_id"`
}

type sourceMetadata struct {
	ChannelName       string         `json:"channel_name"`
	Title             *string        `json:"title,omitempty"`
	LiveCategory      *string        `json:"live_category,omitempty"`
	LiveCategoryValue *string        `json:"live_category_value,omitempty"`
	OpenDate          *string        `json:"open_date,omitempty"`
	Public            publicMetadata `json:"integrated_recorder_public_v1"`
}

// publicMetadata is a deliberately small, versioned projection for Core. It
// contains only values already returned by the public live-detail endpoint.
type publicMetadata struct {
	ChannelID   string     `json:"channel_id"`
	ChannelName string     `json:"channel_name"`
	Title       *string    `json:"title,omitempty"`
	Category    *string    `json:"category,omitempty"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	Access      string     `json:"access,omitempty"`
}

func (c *apiClient) liveDetail(ctx context.Context, channelID string) (*liveDetail, error) {
	content, err := c.getContent(ctx, fmt.Sprintf("%s/service/v2/channels/%s/live-detail", c.baseURL, channelID))
	if err != nil || content == nil {
		return nil, err
	}
	return parseLiveDetail(content)
}

func (c *apiClient) livePlayback(ctx context.Context, channelID string) (*playbackDocument, error) {
	content, err := c.getContent(ctx, fmt.Sprintf("%s/service/v1/channels/%s/live-playback-json", c.baseURL, channelID))
	if err != nil || content == nil {
		return nil, err
	}
	fields, err := objectFields(content)
	if err != nil {
		return nil, errMalformedResponse()
	}
	raw, ok := fields["playbackJson"]
	if !ok {
		return nil, errMalformedResponse()
	}
	return parsePlayback(raw)
}

func (c *apiClient) getContent(ctx context.Context, endpoint string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errUpstream()
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", firefoxUserAgent)
	if c.session != (session{}) {
		if (req.URL.Scheme != "https" || req.URL.Host != "api.chzzk.naver.com" || req.URL.User != nil) && endpoint != statusURL {
			return nil, errUpstream()
		}
		req.AddCookie(&http.Cookie{Name: "NID_AUT", Value: c.session.aut})
		req.AddCookie(&http.Cookie{Name: "NID_SES", Value: c.session.ses})
	}
	response, err := c.httpClient.Do(req)
	if err != nil {
		return nil, errUpstream()
	}
	defer response.Body.Close()
	if response.StatusCode == 401 && c.session != (session{}) {
		return nil, expired()
	}
	if response.StatusCode != http.StatusOK {
		return nil, errUpstream()
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil || len(body) > maxResponseBytes {
		return nil, errUpstream()
	}
	var envelope struct {
		Code    *int            `json:"code"`
		Content json.RawMessage `json:"content"`
	}
	if c.session != (session{}) && (bytes.Contains(body, []byte(c.session.aut)) || bytes.Contains(body, []byte(c.session.ses))) {
		return nil, errMalformedResponse()
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Code == nil {
		return nil, errMalformedResponse()
	}
	if *envelope.Code == 401 && c.session != (session{}) {
		return nil, expired()
	}
	if *envelope.Code != http.StatusOK {
		return nil, errUpstream()
	}
	if len(envelope.Content) == 0 {
		return nil, errMalformedResponse()
	}
	if bytes.Equal(bytes.TrimSpace(envelope.Content), []byte("null")) {
		return nil, nil
	}
	return envelope.Content, nil
}

func parseLiveDetail(raw json.RawMessage) (*liveDetail, error) {
	fields, err := objectFields(raw)
	if err != nil {
		return nil, errMalformedResponse()
	}
	statusRaw, ok := fields["status"]
	if !ok {
		return nil, errMalformedResponse()
	}
	var status string
	if json.Unmarshal(statusRaw, &status) != nil || status == "" {
		return nil, errMalformedResponse()
	}
	if status != "OPEN" {
		return &liveDetail{Status: status}, nil
	}

	liveIDRaw, hasLiveID := fields["liveId"]
	titleRaw, hasTitle := fields["liveTitle"]
	categoryRaw, hasCategory := fields["liveCategory"]
	categoryValueRaw, hasCategoryValue := fields["liveCategoryValue"]
	adultRaw, hasAdult := fields["adult"]
	channelRaw, hasChannel := fields["channel"]
	timeMachineRaw, hasTimeMachine := fields["timeMachineActive"]
	playbackRaw, hasPlayback := fields["livePlaybackJson"]
	if !hasLiveID || !hasTitle || !hasCategory || !hasCategoryValue || !hasAdult || !hasChannel || !hasTimeMachine || !hasPlayback {
		return nil, errMalformedResponse()
	}
	liveID, err := parseLiveID(liveIDRaw)
	if err != nil {
		return nil, errMalformedResponse()
	}
	title, err := nullableString(titleRaw)
	if err != nil {
		return nil, errMalformedResponse()
	}
	category, err := nullableString(categoryRaw)
	if err != nil {
		return nil, errMalformedResponse()
	}
	categoryValue, err := nullableString(categoryValueRaw)
	if err != nil {
		return nil, errMalformedResponse()
	}
	var adult bool
	if bytes.Equal(bytes.TrimSpace(adultRaw), []byte("null")) || json.Unmarshal(adultRaw, &adult) != nil {
		return nil, errMalformedResponse()
	}
	var channelFields map[string]json.RawMessage
	if json.Unmarshal(channelRaw, &channelFields) != nil || channelFields == nil {
		return nil, errMalformedResponse()
	}
	channelNameRaw, ok := channelFields["channelName"]
	if !ok {
		return nil, errMalformedResponse()
	}
	var channelName string
	if json.Unmarshal(channelNameRaw, &channelName) != nil || channelName == "" {
		return nil, errMalformedResponse()
	}
	var timeMachine bool
	if json.Unmarshal(timeMachineRaw, &timeMachine) != nil {
		return nil, errMalformedResponse()
	}
	if !validPlaybackValueType(playbackRaw) {
		return nil, errMalformedResponse()
	}

	detail := &liveDetail{
		LiveID:            liveID,
		Status:            status,
		Title:             title,
		Category:          category,
		CategoryValue:     categoryValue,
		Adult:             adult,
		ChannelName:       channelName,
		TimeMachineActive: timeMachine,
		LivePlaybackJSON:  playbackRaw,
	}
	_ = json.Unmarshal(fields["userAdultStatus"], &detail.UserAdultStatus)
	if openDateRaw, exists := fields["openDate"]; exists {
		var openDate string
		if json.Unmarshal(openDateRaw, &openDate) == nil && openDate != "" {
			detail.OpenDate = &openDate
		}
	}
	return detail, nil
}

func parseLiveID(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	var id string
	if len(raw) > 0 && raw[0] == '"' {
		if json.Unmarshal(raw, &id) != nil {
			return "", fmt.Errorf("invalid live id")
		}
	} else {
		id = string(bytes.TrimSpace(raw))
	}
	if !decimalIDPattern.MatchString(id) {
		return "", fmt.Errorf("invalid live id")
	}
	value, err := strconv.ParseUint(id, 10, 64)
	if err != nil || value == 0 {
		return "", fmt.Errorf("invalid live id")
	}
	return strconv.FormatUint(value, 10), nil
}

func nullableString(raw json.RawMessage) (*string, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return nil, fmt.Errorf("invalid nullable string")
	}
	return &value, nil
}

func validPlaybackValueType(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return len(trimmed) != 0
	}
	if trimmed[0] == '"' {
		var value string
		return json.Unmarshal(trimmed, &value) == nil
	}
	return trimmed[0] == '{'
}

func parsePlayback(raw json.RawMessage) (*playbackDocument, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var encoded string
		if json.Unmarshal(trimmed, &encoded) != nil {
			return nil, errMalformedResponse()
		}
		trimmed = []byte(encoded)
	}
	fields, err := objectFields(trimmed)
	if err != nil {
		return nil, errMalformedResponse()
	}
	mediaRaw, ok := fields["media"]
	if !ok || bytes.Equal(bytes.TrimSpace(mediaRaw), []byte("null")) {
		return nil, errMalformedResponse()
	}
	var entries []playbackEntry
	if json.Unmarshal(mediaRaw, &entries) != nil || entries == nil {
		return nil, errMalformedResponse()
	}
	for _, entry := range entries {
		if entry.MediaID == "" || entry.Protocol == "" || !validAbsoluteHTTPURL(entry.Path) {
			return nil, errMalformedResponse()
		}
	}
	return &playbackDocument{Media: entries}, nil
}

func objectFields(raw []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, fmt.Errorf("expected JSON object")
	}
	return fields, nil
}

func selectHLS(playback *playbackDocument) (string, error) {
	for _, entry := range playback.Media {
		if entry.MediaID == "HLS" && entry.Protocol == "HLS" {
			parsed, err := url.Parse(entry.Path)
			if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil {
				return "", errUnsupportedProtocol()
			}
			return entry.Path, nil
		}
	}
	return "", errUnsupportedProtocol()
}

func validAbsoluteHTTPURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.IsAbs() && parsed.Hostname() != "" && parsed.User == nil && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

func parseOpenDate(value *string) *time.Time {
	if value == nil {
		return nil
	}
	kst := time.FixedZone("KST", 9*60*60)
	parsed, err := time.ParseInLocation("2006-01-02 15:04:05", *value, kst)
	if err != nil {
		return nil
	}
	return &parsed
}

func makeRefreshPolicy(manifestURL string) *protocol.RefreshPolicy {
	policy := &protocol.RefreshPolicy{RefreshBeforeSeconds: 300, OnHTTPStatus: []int{http.StatusUnauthorized, http.StatusForbidden}}
	parsed, err := url.Parse(manifestURL)
	if err != nil {
		return policy
	}
	for _, hdnts := range parsed.Query()["hdnts"] {
		match := expiryPattern.FindStringSubmatch(hdnts)
		if len(match) != 2 {
			continue
		}
		seconds, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			continue
		}
		expires := time.Unix(seconds, 0).UTC()
		policy.ExpiresAt = &expires
		break
	}
	return policy
}

func errMalformedResponse() error {
	return adapter.Error("malformed_response", "CHZZK returned an invalid response")
}

func errUpstream() error {
	return adapter.Error("upstream_error", "CHZZK request failed")
}

func errUnsupportedProtocol() error {
	return adapter.Error("unsupported_media_protocol", "CHZZK did not provide a supported HLS source")
}
