package chzzk

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/integrated-recorder/adapter-sdk-go/adapter"
	"github.com/integrated-recorder/adapter-sdk-go/protocol"
)

const (
	channelResourceType     = "channel"
	publicLiveSampleSize    = 20
	maxResourceDisplayBytes = 512
)

var urlLikeDisplay = regexp.MustCompile(`(?i)(?:https?://|ftp://|www\.)`)

type publicLiveListItem struct {
	ChannelID string `json:"channelId"`
	LiveTitle string `json:"liveTitle"`
	Adult     *bool  `json:"adult"`
	Channel   struct {
		ChannelID   string `json:"channelId"`
		ChannelName string `json:"channelName"`
	} `json:"channel"`
}

func (a *Adapter) ListResources(ctx context.Context, p protocol.ResourceListParams) (protocol.ResourcePage, error) {
	if p.Parent != nil || !validResourceBrowseRequest(p.ResourceType, p.Cursor, p.Limit) {
		return protocol.ResourcePage{}, errInvalidResourceRequest()
	}
	items, err := a.publicLiveSample(ctx, browseLimit(p.Limit))
	if err != nil {
		return protocol.ResourcePage{}, err
	}
	return protocol.ResourcePage{Items: makeResources(items)}, nil
}

func (a *Adapter) SearchResources(ctx context.Context, p protocol.ResourceSearchParams) (protocol.ResourcePage, error) {
	if p.Parent != nil || !validResourceBrowseRequest(p.ResourceType, p.Cursor, p.Limit) || len(p.Query) > 1024 {
		return protocol.ResourcePage{}, errInvalidResourceRequest()
	}
	query := strings.TrimSpace(p.Query)
	if query == "" {
		return protocol.ResourcePage{Items: []protocol.Resource{}}, nil
	}
	// Search is intentionally local to the same bounded public listing sample.
	items, err := a.publicLiveSample(ctx, publicLiveSampleSize)
	if err != nil {
		return protocol.ResourcePage{}, err
	}
	query = strings.ToLower(query)
	matched := make([]publicLiveListItem, 0, browseLimit(p.Limit))
	for _, item := range items {
		name := strings.ToLower(safeDisplayText(item.Channel.ChannelName))
		title := strings.ToLower(safeDisplayText(item.LiveTitle))
		if strings.Contains(name, query) || strings.Contains(title, query) {
			matched = append(matched, item)
			if len(matched) == browseLimit(p.Limit) {
				break
			}
		}
	}
	return protocol.ResourcePage{Items: makeResources(matched)}, nil
}

func validResourceBrowseRequest(resourceType, cursor string, limit int) bool {
	return (resourceType == "" || resourceType == channelResourceType) && cursor == "" && limit >= 0
}

func browseLimit(limit int) int {
	if limit == 0 || limit > publicLiveSampleSize {
		return publicLiveSampleSize
	}
	return limit
}

func (a *Adapter) publicLiveSample(ctx context.Context, limit int) ([]publicLiveListItem, error) {
	client := *a.api
	client.session = session{}
	endpoint := client.baseURL + "/service/v1/lives?" + url.Values{"size": []string{strconv.Itoa(limit)}}.Encode()
	content, err := client.getContent(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	if content == nil {
		return []publicLiveListItem{}, nil
	}
	fields, err := objectFields(content)
	if err != nil {
		return nil, errMalformedResponse()
	}
	dataRaw, ok := fields["data"]
	if !ok || bytes.Equal(bytes.TrimSpace(dataRaw), []byte("null")) {
		return nil, errMalformedResponse()
	}
	var rawItems []json.RawMessage
	if json.Unmarshal(dataRaw, &rawItems) != nil || rawItems == nil {
		return nil, errMalformedResponse()
	}
	items := make([]publicLiveListItem, 0, min(len(rawItems), limit))
	seen := make(map[string]struct{}, min(len(rawItems), limit))
	for _, raw := range rawItems {
		var item publicLiveListItem
		if json.Unmarshal(raw, &item) != nil {
			return nil, errMalformedResponse()
		}
		// Missing adult status is not evidence that the broadcast is public.
		if item.Adult == nil || *item.Adult {
			continue
		}
		id := item.Channel.ChannelID
		if id == "" {
			id = item.ChannelID
		}
		if !channelIDPattern.MatchString(id) || (item.ChannelID != "" && !strings.EqualFold(id, item.ChannelID)) {
			continue
		}
		id = strings.ToLower(id)
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		item.Channel.ChannelID = id
		item.Channel.ChannelName = safeDisplayText(item.Channel.ChannelName)
		item.LiveTitle = safeDisplayText(item.LiveTitle)
		if item.Channel.ChannelName == "" && item.LiveTitle == "" {
			continue
		}
		seen[id] = struct{}{}
		items = append(items, item)
		if len(items) == limit {
			break
		}
	}
	return items, nil
}

func makeResources(items []publicLiveListItem) []protocol.Resource {
	resources := make([]protocol.Resource, 0, len(items))
	for _, item := range items {
		name := item.Channel.ChannelName
		title := item.LiveTitle
		display := name
		if title != "" && title != name {
			if display == "" {
				display = title
			} else {
				display += " — " + title
			}
		}
		display = safeDisplayText(display)
		if display == "" {
			continue
		}
		resources = append(resources, protocol.Resource{
			ResourceRef: protocol.ResourceRef{Type: channelResourceType, ID: item.Channel.ChannelID},
			DisplayName: display,
		})
	}
	return resources
}

func safeDisplayText(raw string) string {
	if !utf8.ValidString(raw) || urlLikeDisplay.MatchString(raw) {
		return ""
	}
	for _, r := range raw {
		if unicode.IsControl(r) || strings.ContainsRune("\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069", r) {
			return ""
		}
	}
	value := strings.TrimSpace(raw)
	if len(value) > maxResourceDisplayBytes {
		for len(value) > maxResourceDisplayBytes {
			_, size := utf8.DecodeLastRuneInString(value)
			value = value[:len(value)-size]
		}
		value = strings.TrimSpace(value)
	}
	return value
}

func errInvalidResourceRequest() error {
	return adapter.Error("invalid_input", "unsupported CHZZK resource query")
}
