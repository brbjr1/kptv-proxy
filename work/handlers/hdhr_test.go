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
	add := func(name, source string, attrs map[string]string) {
		sp.Channels.Store(name, &types.Channel{Name: name, Streams: []*types.Stream{{Source: &config.SourceConfig{Name: source}, Attributes: attrs}}})
	}
	add("News One", "Sapphire", map[string]string{"group-title": "US - News"})
	add("Hidden One", "Sapphire", map[string]string{"group-title": "Adult"})
	add("Hidden Two", "Sapphire", map[string]string{"group-title": "Adult | HD"})
	add("Hidden Three", "Sapphire", map[string]string{"tvg-group": "live", "kptv-original-group": "Adult"})
	add("Hidden Four", "Sapphire_Adult", map[string]string{"group-title": "live"})
	w := httptest.NewRecorder()
	handleHDHRLineup(sp)(w, httptest.NewRequest("GET", "/lineup.json", nil))
	if body := w.Body.String(); !strings.Contains(body, "News One") || strings.Contains(body, "Hidden") {
		t.Fatalf("wrong lineup: %s", body)
	}
}
