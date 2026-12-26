package chzzk

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/integrated-recorder/adapter-sdk-go/adapter"
)

const (
	apiOrigin = "https://api.chzzk.naver.com"
	statusURL = "https://comm-api.game.naver.com/nng_main/v1/user/getUserStatus"
)

var recentSessionTTL = 2 * time.Minute

type session struct{ aut, ses string }

// Protocol v1 supplies configuration to resolve, watch and metadata, but not
// refresh. Retain only the current installation session in process memory.
// Metadata re-supplies it every 30s. Never persist it in MediaSource or State.
type recentSession struct {
	sync.Mutex
	value session
	timer *time.Timer
}

func (a *Adapter) client(secrets map[string]string, refresh bool) (*apiClient, error) {
	c := *a.api
	r := &a.recent
	r.Lock()
	defer r.Unlock()
	if !refresh {
		if r.timer != nil {
			r.timer.Stop()
			r.timer = nil
		}
		r.value = session{}
		s := session{secrets["NID_AUT"], secrets["NID_SES"]}
		if s != (session{}) {
			for _, v := range []string{s.aut, s.ses} {
				if v == "" || len(v) > 4096 || strings.ContainsAny(v, " ,;\"\\") || (&http.Cookie{Name: "session", Value: v}).Valid() != nil {
					return nil, adapter.Error("configuration_required", "Set both Naver session values")
				}
			}
			r.value = s
			var timer *time.Timer
			timer = time.AfterFunc(recentSessionTTL, func() {
				r.Lock()
				defer r.Unlock()
				if r.timer == timer {
					r.value = session{}
					r.timer = nil
				}
			})
			r.timer = timer
		}
	}
	c.session = r.value
	return &c, nil
}

func (c *apiClient) authorize(ctx context.Context, d *liveDetail) error {
	if !isOpen(d) || !d.Adult {
		return nil
	}
	if c.session == (session{}) {
		return adapter.Error("authentication_required", "Naver login required")
	}
	if d.UserAdultStatus == "ADULT" {
		return nil
	}
	raw, err := c.getContent(ctx, statusURL)
	if err != nil {
		return err
	}
	var status struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if json.Unmarshal(raw, &status) != nil || status.LoggedIn == nil {
		return errMalformedResponse()
	}
	if !*status.LoggedIn {
		return expired()
	}
	if d.UserAdultStatus == "" {
		return errMalformedResponse()
	}
	return adapter.Error("interaction_required", "Naver adult verification required")
}

func expired() error { return adapter.Error("configuration_required", "Renew the Naver session") }
