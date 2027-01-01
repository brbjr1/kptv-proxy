package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"kptv-proxy/work/config"
	"kptv-proxy/work/proxy"
	"kptv-proxy/work/types"

	"github.com/puzpuzpuz/xsync/v3"
)

func TestLineupWithoutLoginHidesAdult(t *testing.T) {
	sp := &proxy.StreamProxy{Config: &config.Config{}, Channels: xsync.NewMapOf[string, *types.Channel]()}
	for name, group := range map[string]string{"News One": "US - News", "Hidden One": "Adult"} {
		sp.Channels.Store(name, &types.Channel{Name: name, Streams: []*types.Stream{{Attributes: map[string]string{"group-title": group}}}})
	}
	w := httptest.NewRecorder()
	handleHDHRLineup(sp)(w, httptest.NewRequest("GET", "/lineup.json", nil))
	if body := w.Body.String(); !strings.Contains(body, "News One") || strings.Contains(body, "Hidden One") {
		t.Fatalf("wrong lineup: %s", body)
	}
}
