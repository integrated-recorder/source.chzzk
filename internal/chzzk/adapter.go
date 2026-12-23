package chzzk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/integrated-recorder/adapter-sdk-go/adapter"
	"github.com/integrated-recorder/adapter-sdk-go/protocol"
)

const channelIDField = "channel"

// version is set from the release tag by the release workflow.
var version = "0.1.1-dev"

var channelIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)

// Adapter resolves authorized CHZZK live streams to their HLS master.
type Adapter struct {
	api    *apiClient
	recent recentSession
}

// NewAdapter creates an adapter connected to the public CHZZK API.
func NewAdapter() *Adapter {
	return newAdapter(apiOrigin, &http.Client{Timeout: 15 * time.Second})
}

func newAdapter(apiBase string, client *http.Client) *Adapter {
	if client == nil {
		client = &http.Client{}
	}
	copy := *client
	copy.Jar = nil
	copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if copy.Timeout <= 0 {
		copy.Timeout = 15 * time.Second
	}
	return &Adapter{api: &apiClient{baseURL: strings.TrimRight(apiBase, "/"), httpClient: &copy}}
}

func (*Adapter) Descriptor() protocol.Descriptor {
	return protocol.Descriptor{
		ID:              "chzzk",
		Name:            "CHZZK",
		Version:         version,
		ProtocolVersion: protocol.Version,
		Capabilities: []string{
			protocol.CapabilityResolve,
			protocol.CapabilityWatch,
			protocol.CapabilityMetadata,
			protocol.CapabilityRefresh,
		},
		InputSchema: protocol.Schema{Fields: []protocol.Field{{
			Key:         channelIDField,
			Control:     "text",
			Label:       "CHZZK channel ID or live URL",
			Description: "A 32-character channel ID or canonical CHZZK live URL.",
			Required:    true,
			Constraints: &protocol.Constraints{Pattern: `^(?:[0-9A-Fa-f]{32}|https?://chzzk\.naver\.com/live/[0-9A-Fa-f]{32}/?)$`},
		}}},
		ConfigurationSchema: protocol.Schema{Fields: []protocol.Field{
			{Key: "NID_AUT", Control: "secret", Label: "NID_AUT", Description: "Optional Naver session for all users of this installation. Use HTTPS."},
			{Key: "NID_SES", Control: "secret", Label: "NID_SES", Description: "Set or clear both values together. Login required = sign in, configuration required = renew session, interaction required = verify age on Naver."},
		}},
		MediaTypes: []string{"hls"},
	}
}

func (a *Adapter) Resolve(ctx context.Context, p protocol.ResolveParams) (protocol.ResolveResult, error) {
	channelID, err := parseInput(p.Input)
	if err != nil {
		return protocol.ResolveResult{}, err
	}
	client, err := a.client(p.Secrets, false)
	if err != nil {
		return protocol.ResolveResult{}, err
	}
	detail, err := client.liveDetail(ctx, channelID)
	if err != nil {
		return protocol.ResolveResult{}, err
	}
	if !isOpen(detail) {
		return protocol.ResolveResult{}, errNotLive()
	}
	if err := client.authorize(ctx, detail); err != nil {
		return protocol.ResolveResult{}, err
	}
	media, err := client.resolveMedia(ctx, channelID, detail)
	if err != nil {
		return protocol.ResolveResult{}, err
	}
	return protocol.ResolveResult{Media: media}, nil
}

func (a *Adapter) WatchCheck(ctx context.Context, p protocol.WatchCheckParams) (protocol.WatchCheckResult, error) {
	channelID, err := parseInput(p.Input)
	if err != nil {
		return protocol.WatchCheckResult{}, err
	}
	client, err := a.client(p.Secrets, false)
	if err != nil {
		return protocol.WatchCheckResult{}, err
	}
	detail, err := client.liveDetail(ctx, channelID)
	if err != nil {
		return protocol.WatchCheckResult{}, err
	}
	if !isOpen(detail) {
		return protocol.WatchCheckResult{State: "offline"}, nil
	}
	result := protocol.WatchCheckResult{State: "live", SessionRef: detail.LiveID}
	if detail.Title != nil {
		result.Title = *detail.Title
	}
	result.StartedAt = parseOpenDate(detail.OpenDate)
	if err := client.authorize(ctx, detail); err != nil {
		return protocol.WatchCheckResult{}, err
	}
	media, err := client.resolveMedia(ctx, channelID, detail)
	if err != nil {
		return protocol.WatchCheckResult{}, err
	}
	result.Media = &media
	return result, nil
}

func (a *Adapter) Metadata(ctx context.Context, p protocol.MetadataParams) (protocol.MetadataResult, error) {
	channelID, liveID, err := parseCurrent(p.Current)
	if err != nil {
		return protocol.MetadataResult{}, err
	}
	client, err := a.client(p.Secrets, false)
	if err != nil {
		return protocol.MetadataResult{}, err
	}
	detail, err := client.liveDetail(ctx, channelID)
	if err != nil {
		return protocol.MetadataResult{}, err
	}
	if !isOpen(detail) {
		return protocol.MetadataResult{}, errNotLive()
	}
	if detail.LiveID != liveID {
		return protocol.MetadataResult{}, errBroadcastChanged()
	}
	if err := client.authorize(ctx, detail); err != nil {
		return protocol.MetadataResult{}, err
	}
	metadata := protocol.StreamMetadata{}
	if detail.Title != nil {
		metadata.Title = detail.Title
	}
	return protocol.MetadataResult{Metadata: metadata}, nil
}

func (a *Adapter) Refresh(ctx context.Context, p protocol.RefreshParams) (protocol.RefreshResult, error) {
	channelID, liveID, err := parseCurrent(p.Current)
	if err != nil {
		return protocol.RefreshResult{}, err
	}
	client, err := a.client(nil, true)
	if err != nil {
		return protocol.RefreshResult{}, err
	}
	detail, err := client.liveDetail(ctx, channelID)
	if err != nil {
		return protocol.RefreshResult{}, err
	}
	if !isOpen(detail) {
		return protocol.RefreshResult{}, errNotLive()
	}
	if detail.LiveID != liveID {
		return protocol.RefreshResult{}, errBroadcastChanged()
	}
	if err := client.authorize(ctx, detail); err != nil {
		return protocol.RefreshResult{}, err
	}
	media, err := client.resolveMedia(ctx, channelID, detail)
	if err != nil {
		return protocol.RefreshResult{}, err
	}
	return protocol.RefreshResult{Media: media}, nil
}

func (a *apiClient) resolveMedia(ctx context.Context, channelID string, detail *liveDetail) (protocol.MediaSource, error) {
	var manifestURL string
	var playback *playbackDocument
	usedTimeMachinePlayback := false
	if detail.TimeMachineActive {
		// Keep live-detail playback when the optional time-machine source is unusable.
		if timeMachine, err := a.livePlayback(ctx, channelID); err == nil && timeMachine != nil {
			if selected, err := selectHLS(timeMachine); err == nil {
				manifestURL = selected
				usedTimeMachinePlayback = true
			}
		}
	}
	if manifestURL == "" {
		var err error
		playback, err = parsePlayback(detail.LivePlaybackJSON)
		if err != nil {
			return protocol.MediaSource{}, err
		}
		if playback == nil {
			return protocol.MediaSource{}, errPlaybackUnavailable()
		}
		manifestURL, err = selectHLS(playback)
		if err != nil {
			return protocol.MediaSource{}, err
		}
	}
	refresh, err := json.Marshal(refreshReference{ChannelID: channelID, LiveID: detail.LiveID})
	if err != nil {
		return protocol.MediaSource{}, err
	}
	metadata, err := json.Marshal(sourceMetadata{
		ChannelName:       detail.ChannelName,
		Title:             detail.Title,
		LiveCategory:      detail.Category,
		LiveCategoryValue: detail.CategoryValue,
		OpenDate:          detail.OpenDate,
	})
	if err != nil {
		return protocol.MediaSource{}, err
	}
	media := protocol.MediaSource{
		Type:          "hls",
		ManifestURL:   manifestURL,
		SessionRef:    detail.LiveID,
		Refresh:       refresh,
		Metadata:      metadata,
		RefreshPolicy: makeRefreshPolicy(manifestURL),
	}
	if usedTimeMachinePlayback {
		// This endpoint supplies CHZZK's rewind HLS playlist. Core observes its
		// current coordinates; the plugin does not infer a fixed DVR duration.
		media.HistoricalAvailability = &protocol.HistoricalAvailability{
			Mode:                  protocol.HistoricalModeManifest,
			HistoricalManifestURL: manifestURL,
		}
		// Streamlink copies hdnts to __bgda__ for media requests from this
		// playback source. Core applies this bounded transform to media scope.
		media.RequestPolicy = &protocol.RequestPolicy{URLTransform: &protocol.URLTransformPolicy{
			Rules: []protocol.URLTransformRule{{
				Scopes: []protocol.ResourceRequestScope{protocol.RequestScopeMedia},
				QueryParameters: []protocol.QueryParameterPropagation{{
					From: "hdnts",
					To:   "__bgda__",
				}},
			}},
		}}
	}
	return media, nil
}

func parseInput(raw json.RawMessage) (string, error) {
	var fields map[string]json.RawMessage
	if err := protocol.DecodeObject(raw, &fields); err != nil || len(fields) != 1 {
		return "", errInvalidInput()
	}
	value, ok := fields[channelIDField]
	if !ok {
		return "", errInvalidInput()
	}
	var channel string
	if err := json.Unmarshal(value, &channel); err != nil || strings.TrimSpace(channel) != channel || channel == "" {
		return "", errInvalidInput()
	}
	if channelIDPattern.MatchString(channel) {
		return strings.ToLower(channel), nil
	}

	parsed, err := url.Parse(channel)
	if err != nil || parsed.Opaque != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(channel, "#") {
		return "", errInvalidInput()
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errInvalidInput()
	}
	if parsed.Host != "chzzk.naver.com" || parsed.RawPath != "" || parsed.EscapedPath() != parsed.Path {
		return "", errInvalidInput()
	}
	path := strings.TrimSuffix(parsed.Path, "/")
	const prefix = "/live/"
	if !strings.HasPrefix(path, prefix) {
		return "", errInvalidInput()
	}
	id := strings.TrimPrefix(path, prefix)
	if !channelIDPattern.MatchString(id) || (parsed.Path != prefix+id && parsed.Path != prefix+id+"/") {
		return "", errInvalidInput()
	}
	return strings.ToLower(id), nil
}

func parseCurrent(current protocol.MediaSource) (channelID, liveID string, err error) {
	if current.Type != "hls" || len(current.Refresh) == 0 {
		return "", "", errInvalidMedia()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(current.Refresh, &fields) != nil || len(fields) != 2 {
		return "", "", errInvalidMedia()
	}
	var reference refreshReference
	if json.Unmarshal(current.Refresh, &reference) != nil || !channelIDPattern.MatchString(reference.ChannelID) || !decimalIDPattern.MatchString(reference.LiveID) {
		return "", "", errInvalidMedia()
	}
	reference.ChannelID = strings.ToLower(reference.ChannelID)
	if current.SessionRef != reference.LiveID {
		return "", "", errInvalidMedia()
	}
	return reference.ChannelID, reference.LiveID, nil
}

func isOpen(detail *liveDetail) bool { return detail != nil && detail.Status == "OPEN" }

func errInvalidInput() error {
	return adapter.Error("invalid_input", "channel must be a CHZZK channel ID or live URL")
}
func errInvalidMedia() error {
	return adapter.Error("invalid_media", "current CHZZK media reference is invalid")
}
func errNotLive() error { return adapter.Error("not_live", "CHZZK channel is not live") }
func errBroadcastChanged() error {
	return adapter.Error("broadcast_changed", "CHZZK broadcast changed")
}
func errPlaybackUnavailable() error {
	return adapter.Error("playback_unavailable", "CHZZK live playback is unavailable")
}
