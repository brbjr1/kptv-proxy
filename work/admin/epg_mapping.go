package admin

import (
	"encoding/json"
	"kptv-proxy/work/handlers"
	"kptv-proxy/work/proxy"
	"net/http"
	"strings"
)

func handleValidateEPGMapping(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		target := strings.TrimSpace(r.URL.Query().Get("account"))
		reports := make([]handlers.EPGMappingReport, 0, len(sp.Config.XCOutputAccounts))
		for i := range sp.Config.XCOutputAccounts {
			acc := &sp.Config.XCOutputAccounts[i]
			if target != "" && !strings.EqualFold(target, acc.Name) && !strings.EqualFold(target, acc.Username) {
				continue
			}
			reports = append(reports, handlers.BuildEPGMappingReport(sp, acc))
		}

		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"reports": reports,
		})
	}
}
