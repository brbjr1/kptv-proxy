package filter

import (
	"testing"

	"kptv-proxy/work/config"
	"kptv-proxy/work/types"
	"kptv-proxy/work/utils"
)

func TestSourcesOnOneURLKeepTheirOwnFilter(t *testing.T) {
	utils.InitContentRegexes()
	fm := NewFilterManager()
	for include, want := range map[string]string{"(?i)^US": "News One", "(?i)^Adult": "Hidden One"} {
		source := &config.SourceConfig{Name: want, URL: "http://portal", LiveIncludeRegex: include}
		streams := []*types.Stream{
			{Name: "News One", Source: source, Attributes: map[string]string{"group-title": "US - News"}},
			{Name: "Hidden One", Source: source, Attributes: map[string]string{"group-title": "Adult"}},
		}
		if got := FilterStreams(streams, source, fm); len(got) != 1 || got[0].Name != want {
			t.Fatalf("%s: got %v", include, got)
		}
	}
}
