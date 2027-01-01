package handlers

import "testing"

func TestGuideListsChannelsWithoutGuideOnce(t *testing.T) {
	plain, known := guideChannelAccess{DisplayName: "Plain"}, guideChannelAccess{DisplayName: "Known"}
	accessible := map[string]guideChannelAccess{"plain": plain, "12": plain, "known": known, "known.id": known}
	got := addChannelsWithoutGuide([]guideChannelOut{{ChannelID: "known.id", DisplayName: "Known"}}, accessible)
	if len(got) != 2 || got[0].ChannelID != "known.id" || got[1].DisplayName != "Plain" {
		t.Fatalf("got %+v", got)
	}
}
