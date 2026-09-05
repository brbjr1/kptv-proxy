package admin

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"kptv-proxy/work/proxy"
	"kptv-proxy/work/types"
)

// handleGetSourceGroups returns unique current group names for a given source.
func handleGetSourceGroups(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sourceName := strings.TrimSpace(r.URL.Query().Get("source"))
		if sourceName == "" {
			http.Error(w, "missing source query parameter", http.StatusBadRequest)
			return
		}

		groups := make(map[string]struct{})
		sp.Channels.Range(func(_ string, channel *types.Channel) bool {
			channel.Mu.RLock()
			for _, s := range channel.Streams {
				if s == nil || s.Source == nil || !strings.EqualFold(strings.TrimSpace(s.Source.Name), sourceName) {
					continue
				}
				group := strings.TrimSpace(s.Attributes["kptv-original-group"])
				if group == "" {
					group = strings.TrimSpace(s.Attributes["group-title"])
				}
				if group == "" {
					group = strings.TrimSpace(s.Attributes["tvg-group"])
				}
				if group != "" {
					groups[group] = struct{}{}
				}
			}
			channel.Mu.RUnlock()
			return true
		})

		out := make([]string, 0, len(groups))
		for g := range groups {
			out = append(out, g)
		}
		sort.Strings(out)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"source": sourceName,
			"groups": out,
		})
	}
}
