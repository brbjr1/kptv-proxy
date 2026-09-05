package handlers

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"html"
	"io"
	"kptv-proxy/work/config"
	"kptv-proxy/work/logger"
	"kptv-proxy/work/proxy"
	"kptv-proxy/work/types"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
)

// EPGMappingReport summarizes playlist/XMLTV ID alignment for an XC account.
type EPGMappingReport struct {
	Account             string   `json:"account"`
	LiveStreams         int      `json:"liveStreams"`
	PlaylistEPGIDs      int      `json:"playlistEpgIds"`
	XMLTVChannels       int      `json:"xmltvChannels"`
	XMLTVProgrammes     int      `json:"xmltvProgrammes"`
	MatchedIDs          int      `json:"matchedIds"`
	MissingPlaylistIDs  []string `json:"missingPlaylistIds"`
}

// xcUserInfo represents the user_info block in XC API responses.
type xcUserInfo struct {
	Username             string   `json:"username"`
	Password             string   `json:"password"`
	Message              string   `json:"message"`
	Auth                 int      `json:"auth"`
	Status               string   `json:"status"`
	ExpDate              *string  `json:"exp_date"`
	IsTrial              string   `json:"is_trial"`
	ActiveCons           string   `json:"active_cons"`
	CreatedAt            string   `json:"created_at"`
	MaxConnections       string   `json:"max_connections"`
	AllowedOutputFormats []string `json:"allowed_output_formats"`
}

// xcServerInfo represents the server_info block in XC API responses.
type xcServerInfo struct {
	URL            string `json:"url"`
	Port           string `json:"port"`
	HTTPSPort      string `json:"https_port"`
	ServerProtocol string `json:"server_protocol"`
	RTMPPort       string `json:"rtmp_port"`
	Timezone       string `json:"timezone"`
	TimestampNow   int64  `json:"timestamp_now"`
	TimeNow        string `json:"time_now"`
}

// xcStream represents a stream entry (live, VOD, or series) in XC API output.
type xcStream struct {
	Num                int    `json:"num"`
	Name               string `json:"name"`
	StreamType         string `json:"stream_type"`
	StreamID           int    `json:"stream_id"`
	StreamIcon         string `json:"stream_icon"`
	EPGChannelID       string `json:"epg_channel_id"`
	TVGID              string `json:"tvg_id,omitempty"`
	Added              string `json:"added"`
	CategoryID         string `json:"category_id"`
	CustomSid          string `json:"custom_sid"`
	TVArchive          int    `json:"tv_archive"`
	DirectSource       string `json:"direct_source"`
	TVArchiveDuration  int    `json:"tv_archive_duration"`
	ContainerExtension string `json:"container_extension,omitempty"`
}

// xcCategory represents a category in XC API output.
type xcCategory struct {
	CategoryID   string `json:"category_id"`
	CategoryName string `json:"category_name"`
	ParentID     int    `json:"parent_id"`
}

// xcChannelBatch is a lightweight name+channel pair for sorted iteration.
type xcChannelBatch struct {
	name    string
	channel *types.Channel
}

// getSortedChannels snapshots the channel map and returns it sorted alphabetically
// by channel name. All XC output functions must use this instead of ranging the
// map directly to guarantee consistent ordering across every response.
func getSortedChannels(sp *proxy.StreamProxy) []xcChannelBatch {
	batch := make([]xcChannelBatch, 0, 1000)
	sp.Channels.Range(func(name string, ch *types.Channel) bool {
		batch = append(batch, xcChannelBatch{name, ch})
		return true
	})
	sort.Slice(batch, func(i, j int) bool {
		return strings.ToLower(batch[i].name) < strings.ToLower(batch[j].name)
	})
	return batch
}

// streamIDFromName generates a stable positive integer stream ID from a channel name
// using FNV32a hashing to produce consistent IDs across restarts.
func streamIDFromName(name string) int {
	h := fnv.New32a()
	h.Write([]byte(name))
	id := int(h.Sum32() & 0x7FFFFFFF)
	if id == 0 {
		id = 1
	}
	return id
}

// categoryIDFromName generates a stable string category ID from a group name.
func categoryIDFromName(name string) string {
	h := fnv.New32a()
	h.Write([]byte(name))
	id := int(h.Sum32() & 0x7FFFFFFF)
	if id == 0 {
		id = 1
	}
	return fmt.Sprintf("%d", id)
}

// findXCAccount locates an XC output account by username and password.
func findXCAccount(cfg *config.Config, username, password string) *config.XCOutputAccount {
	for i := range cfg.XCOutputAccounts {
		acc := &cfg.XCOutputAccounts[i]
		if acc.Username == username && acc.Password == password {
			return acc
		}
	}
	return nil
}

// findChannelByStreamID locates a channel name by its hashed stream ID.
func findChannelByStreamID(sp *proxy.StreamProxy, id int) string {
	var found string
	sp.Channels.Range(func(name string, _ *types.Channel) bool {
		if streamIDFromName(name) == id {
			found = name
			return false
		}
		return true
	})
	return found
}

func isSourceAllowed(account *config.XCOutputAccount, sourceName string) bool {
	// Default behavior: no configured allowlist means allow all sources.
	if account == nil || len(account.AllowedSources) == 0 {
		return true
	}
	for _, allowed := range account.AllowedSources {
		if strings.EqualFold(strings.TrimSpace(allowed), strings.TrimSpace(sourceName)) {
			return true
		}
	}
	return false
}

func accountCanAccessChannel(account *config.XCOutputAccount, ch *types.Channel) bool {
	if account == nil || ch == nil {
		return false
	}
	ch.Mu.RLock()
	defer ch.Mu.RUnlock()
	for _, s := range ch.Streams {
		if s != nil && s.Source != nil && isSourceAllowed(account, s.Source.Name) {
			return true
		}
	}
	return false
}

func resolvePreferredChannelGroup(ch *types.Channel) string {
	if ch == nil {
		return ""
	}
	ch.Mu.RLock()
	defer ch.Mu.RUnlock()
	// Prefer group labels coming from sources that have explicit group mapping configured.
	for _, s := range ch.Streams {
		if s == nil || s.Attributes == nil || s.Source == nil || len(s.Source.GroupMap) == 0 {
			continue
		}
		group := strings.TrimSpace(s.Attributes["group-title"])
		if group == "" {
			group = strings.TrimSpace(s.Attributes["tvg-group"])
		}
		if group != "" {
			return group
		}
	}
	for _, s := range ch.Streams {
		if s == nil || s.Attributes == nil {
			continue
		}
		group := strings.TrimSpace(s.Attributes["group-title"])
		if group == "" {
			group = strings.TrimSpace(s.Attributes["tvg-group"])
		}
		if group != "" {
			return group
		}
	}
	return ""
}

// getChannelContentType returns the content type for a channel.
// Caller must hold the channel read lock.
func getChannelContentType(ch *types.Channel) string {
	if len(ch.Streams) == 0 {
		return "live"
	}
	streamURL := strings.ToLower(ch.Streams[0].URL)
	if strings.Contains(streamURL, "/series/") {
		return "series"
	}
	if strings.Contains(streamURL, "/vod/") || strings.Contains(streamURL, "/movie/") || strings.Contains(streamURL, "/movies/") {
		return "vod"
	}
	return "live"
}

// buildXCServerInfo constructs the server_info block from the configured base URL.
func buildXCServerInfo(baseURL string) xcServerInfo {
	protocol := "http"
	host := baseURL
	port := "80"

	if strings.HasPrefix(baseURL, "https://") {
		protocol = "https"
		host = strings.TrimPrefix(baseURL, "https://")
		port = "443"
	} else {
		host = strings.TrimPrefix(host, "http://")
	}

	if idx := strings.LastIndex(host, ":"); idx != -1 {
		port = host[idx+1:]
		host = host[:idx]
	}

	return xcServerInfo{
		URL:            host,
		Port:           port,
		HTTPSPort:      "443",
		ServerProtocol: protocol,
		RTMPPort:       "1935",
		Timezone:       "UTC",
		TimestampNow:   time.Now().Unix(),
		TimeNow:        time.Now().Format("2006-01-02 15:04:05"),
	}
}

func effectiveAccountBaseURL(account *config.XCOutputAccount, fallback string) string {
	if account != nil {
		override := strings.TrimSpace(account.BaseURLOverride)
		if override != "" {
			return strings.TrimRight(override, "/")
		}
	}
	return strings.TrimRight(strings.TrimSpace(fallback), "/")
}

// buildXCUserInfo constructs the user_info block for an XC output account.
func buildXCUserInfo(account *config.XCOutputAccount) xcUserInfo {
	return xcUserInfo{
		Username:             account.Username,
		Password:             account.Password,
		Message:              "",
		Auth:                 1,
		Status:               "Active",
		ExpDate:              nil,
		IsTrial:              "0",
		ActiveCons:           fmt.Sprintf("%d", account.ActiveConns.Load()),
		CreatedAt:            "0",
		MaxConnections:       fmt.Sprintf("%d", account.MaxConnections),
		AllowedOutputFormats: []string{"ts", "m3u8"},
	}
}

// buildStreamList iterates sorted channels and builds the XC stream list for a
// given content type. Channels are always ordered alphabetically by name.
func buildStreamList(sp *proxy.StreamProxy, account *config.XCOutputAccount, contentType, baseURL, username, password string) []xcStream {
	var streams []xcStream
	num := 1

	for _, item := range getSortedChannels(sp) {
		if !accountCanAccessChannel(account, item.channel) {
			continue
		}
		item.channel.Mu.RLock()

		if len(item.channel.Streams) == 0 {
			item.channel.Mu.RUnlock()
			continue
		}

		chType := getChannelContentType(item.channel)
		if chType != contentType {
			item.channel.Mu.RUnlock()
			continue
		}

		attrs := item.channel.Streams[0].Attributes
		item.channel.Mu.RUnlock()

		streamID := streamIDFromName(item.name)
		group := resolvePreferredChannelGroup(item.channel)
		if group == "" {
			group = attrs["group-title"]
		}
		logo := attrs["tvg-logo"]
		tvgID := strconv.Itoa(streamID)
		if strings.TrimSpace(tvgID) == "" {
			tvgID = attrs["channel-id"]
		}
		// Use numeric XC stream IDs for EPG mapping fields for maximum client compatibility.
		// XMLTV output is remapped server-side to the same IDs for this account.
		mappedEPGID := strconv.Itoa(streamID)

		var directURL string
		switch contentType {
		case "vod":
			directURL = fmt.Sprintf("%s/movie/%s/%s/%d.ts", baseURL, username, password, streamID)
		case "series":
			directURL = fmt.Sprintf("%s/series/%s/%s/%d.ts", baseURL, username, password, streamID)
		default:
			directURL = fmt.Sprintf("%s/live/%s/%s/%d.ts", baseURL, username, password, streamID)
		}

		s := xcStream{
			Num:               num,
			Name:              item.name,
			StreamType:        contentType,
			StreamID:          streamID,
			StreamIcon:        logo,
			EPGChannelID:      mappedEPGID,
			TVGID:             mappedEPGID,
			Added:             "0",
			CategoryID:        categoryIDFromName(group),
			CustomSid:         "",
			TVArchive:         0,
			DirectSource:      directURL,
			TVArchiveDuration: 0,
		}
		if contentType == "vod" || contentType == "series" {
			s.ContainerExtension = "ts"
		}

		streams = append(streams, s)
		num++
	}

	return streams
}

// buildCategoryList iterates sorted channels and returns unique categories for a
// given content type. Category order follows first-seen in alphabetical channel order.
func buildCategoryList(sp *proxy.StreamProxy, account *config.XCOutputAccount, contentType string) []xcCategory {
	seen := make(map[string]bool)
	var categories []xcCategory

	for _, item := range getSortedChannels(sp) {
		if !accountCanAccessChannel(account, item.channel) {
			continue
		}
		item.channel.Mu.RLock()

		if len(item.channel.Streams) == 0 {
			item.channel.Mu.RUnlock()
			continue
		}

		chType := getChannelContentType(item.channel)
		group := resolvePreferredChannelGroup(item.channel)
		item.channel.Mu.RUnlock()

		if chType != contentType || group == "" || seen[group] {
			continue
		}

		seen[group] = true
		categories = append(categories, xcCategory{
			CategoryID:   categoryIDFromName(group),
			CategoryName: group,
			ParentID:     0,
		})
	}

	return categories
}

// HandleXCPlayerAPI handles /player_api.php requests from Xtream Codes compatible clients.
func HandleXCPlayerAPI(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		username := r.URL.Query().Get("username")
		password := r.URL.Query().Get("password")
		action := r.URL.Query().Get("action")

		w.Header().Set("Content-Type", "application/json")

		account := findXCAccount(sp.Config, username, password)
		if account == nil {
			logger.Debug("{handlers/xcoutput - HandleXCPlayerAPI} Invalid credentials for username: %s", username)
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"user_info": xcUserInfo{Auth: 0, Message: "Invalid credentials"},
			})
			return
		}

		if action != "" {
			if account.ActiveConns.Load() >= int32(account.MaxConnections) {
				logger.Warn("{handlers/xcoutput - HandleXCPlayerAPI} Account %s at connection limit (%d)", account.Name, account.MaxConnections)
				http.Error(w, "Connection limit reached", http.StatusTooManyRequests)
				return
			}
			account.ActiveConns.Add(1)
			defer account.ActiveConns.Add(-1)
		}

		baseURL := effectiveAccountBaseURL(account, sp.Config.BaseURL)
		serverInfo := buildXCServerInfo(baseURL)
		userInfo := buildXCUserInfo(account)

		switch action {
		case "get_live_categories":
			if !account.EnableLive {
				json.NewEncoder(w).Encode([]xcCategory{})
				return
			}
			json.NewEncoder(w).Encode(buildCategoryList(sp, account, "live"))

		case "get_live_streams":
			if !account.EnableLive {
				json.NewEncoder(w).Encode([]xcStream{})
				return
			}
			json.NewEncoder(w).Encode(buildStreamList(sp, account, "live", baseURL, username, password))

		case "get_vod_categories":
			if !account.EnableVOD {
				json.NewEncoder(w).Encode([]xcCategory{})
				return
			}
			json.NewEncoder(w).Encode(buildCategoryList(sp, account, "vod"))

		case "get_vod_streams":
			if !account.EnableVOD {
				json.NewEncoder(w).Encode([]xcStream{})
				return
			}
			json.NewEncoder(w).Encode(buildStreamList(sp, account, "vod", baseURL, username, password))

		case "get_series_categories":
			if !account.EnableSeries {
				json.NewEncoder(w).Encode([]xcCategory{})
				return
			}
			json.NewEncoder(w).Encode(buildCategoryList(sp, account, "series"))

		case "get_series":
			if !account.EnableSeries {
				json.NewEncoder(w).Encode([]xcStream{})
				return
			}
			json.NewEncoder(w).Encode(buildStreamList(sp, account, "series", baseURL, username, password))

		default:
			json.NewEncoder(w).Encode(map[string]interface{}{
				"user_info":   userInfo,
				"server_info": serverInfo,
			})
		}

		logger.Debug("{handlers/xcoutput - HandleXCPlayerAPI} Handled action '%s' for account: %s", action, account.Name)
	}
}

// HandleXCGetPHP handles /get.php requests, returning a sorted M3U playlist.
func HandleXCGetPHP(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		username := r.URL.Query().Get("username")
		password := r.URL.Query().Get("password")
		outputType := r.URL.Query().Get("type")

		account := findXCAccount(sp.Config, username, password)
		if account == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		if outputType == "m3u_plus" || outputType == "m3u" {
			w.Header().Set("Content-Type", "application/x-mpegURL")
			w.Header().Set("Content-Disposition", "attachment; filename=\"playlist.m3u\"")
			writeXCM3UPlaylist(w, sp, account)
			return
		}

		http.Error(w, "Unsupported output type", http.StatusBadRequest)
	}
}

// HandleXCStream handles direct stream requests from XC clients.
func HandleXCStream(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		username := vars["username"]
		password := vars["password"]
		rawID := vars["id"]

		account := findXCAccount(sp.Config, username, password)
		if account == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if account.ActiveConns.Load() >= int32(account.MaxConnections) {
			logger.Warn("{handlers/xcoutput - HandleXCStream} Account %s at connection limit (%d)", account.Name, account.MaxConnections)
			http.Error(w, "Connection limit reached", http.StatusTooManyRequests)
			return
		}
		account.ActiveConns.Add(1)
		defer account.ActiveConns.Add(-1)

		id := rawID
		if dotIdx := strings.LastIndex(rawID, "."); dotIdx != -1 {
			id = rawID[:dotIdx]
		}

		streamID, err := strconv.Atoi(id)
		if err != nil {
			http.Error(w, "Invalid stream ID", http.StatusBadRequest)
			return
		}

		channelName := findChannelByStreamID(sp, streamID)
		if channelName == "" {
			http.Error(w, "Stream not found", http.StatusNotFound)
			return
		}

		channel, exists := sp.Channels.Load(channelName)
		if !exists {
			http.Error(w, "Stream not found", http.StatusNotFound)
			return
		}
		if !accountCanAccessChannel(account, channel) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		logger.Debug("{handlers/xcoutput - HandleXCStream} XC stream: account=%s, id=%d, channel=%s",
			account.Name, streamID, channelName)

		sp.HandleRestreamingClient(w, r, channel)
	}
}

// writeXCM3UPlaylist writes a sorted M3U playlist filtered by account content settings.
func writeXCM3UPlaylist(w http.ResponseWriter, sp *proxy.StreamProxy, account *config.XCOutputAccount) {
	fmt.Fprintf(w, "#EXTM3U\n")
	baseURL := effectiveAccountBaseURL(account, sp.Config.BaseURL)

	for _, item := range getSortedChannels(sp) {
		if !accountCanAccessChannel(account, item.channel) {
			continue
		}
		item.channel.Mu.RLock()

		if len(item.channel.Streams) == 0 {
			item.channel.Mu.RUnlock()
			continue
		}

		contentType := getChannelContentType(item.channel)
		attrs := item.channel.Streams[0].Attributes
		item.channel.Mu.RUnlock()

		if contentType == "live" && !account.EnableLive {
			continue
		}
		if contentType == "vod" && !account.EnableVOD {
			continue
		}
		if contentType == "series" && !account.EnableSeries {
			continue
		}

		streamID := streamIDFromName(item.name)
		logo := attrs["tvg-logo"]
		group := resolvePreferredChannelGroup(item.channel)
		if group == "" {
			group = attrs["group-title"]
		}
		tvgID := strconv.Itoa(streamID)

		fmt.Fprintf(w, "#EXTINF:-1 tvg-id=\"%s\" tvg-name=\"%s\" tvg-logo=\"%s\" group-title=\"%s\",%s\n",
			tvgID, item.name, logo, group, item.name)
		fmt.Fprintf(w, "%s/live/%s/%s/%d.ts\n",
			baseURL, account.Username, account.Password, streamID)
	}
}

// HandleXCXMLTV handles /xmltv.php requests, delegating to the EPG handler.
func HandleXCXMLTV(sp *proxy.StreamProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		username := r.URL.Query().Get("username")
		password := r.URL.Query().Get("password")

		account := findXCAccount(sp.Config, username, password)
		if account == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		logger.Debug("{handlers/xcoutput - HandleXCXMLTV} EPG request for account: %s", account.Name)
		serveXCFilteredEPG(sp, account, w, r)
	}
}

func accountEPGIDMap(sp *proxy.StreamProxy, account *config.XCOutputAccount) map[string]string {
	idMap := make(map[string]string)
	for _, item := range getSortedChannels(sp) {
		if !accountCanAccessChannel(account, item.channel) {
			continue
		}
		item.channel.Mu.RLock()
		if len(item.channel.Streams) == 0 {
			item.channel.Mu.RUnlock()
			continue
		}
		attrs := item.channel.Streams[0].Attributes
		item.channel.Mu.RUnlock()

		id := strings.TrimSpace(attrs["tvg-id"])
		if id == "" {
			id = strings.TrimSpace(attrs["channel-id"])
		}
		if id != "" {
			mapped := strconv.Itoa(streamIDFromName(item.name))
			idMap[id] = mapped
		}
	}
	return idMap
}

func accountEPGTokenMap(sp *proxy.StreamProxy, account *config.XCOutputAccount) map[string]string {
	tokenMap := make(map[string]string)
	for _, item := range getSortedChannels(sp) {
		if !accountCanAccessChannel(account, item.channel) {
			continue
		}
		mapped := strconv.Itoa(streamIDFromName(item.name))
		registerToken(tokenMap, item.name, mapped)

		item.channel.Mu.RLock()
		if len(item.channel.Streams) > 0 && item.channel.Streams[0] != nil {
			s := item.channel.Streams[0]
			registerToken(tokenMap, s.Name, mapped)
			if s.Attributes != nil {
				registerToken(tokenMap, s.Attributes["channel-id"], mapped)
				registerToken(tokenMap, s.Attributes["channel-number"], mapped)
				registerToken(tokenMap, s.Attributes["tvg-chno"], mapped)
				registerToken(tokenMap, s.Attributes["tvg-name"], mapped)
			}
		}
		item.channel.Mu.RUnlock()
	}
	return tokenMap
}

func accountEPGGroupMap(sp *proxy.StreamProxy, account *config.XCOutputAccount) map[string]string {
	groupMap := make(map[string]string)
	for _, item := range getSortedChannels(sp) {
		if !accountCanAccessChannel(account, item.channel) {
			continue
		}
		mapped := strconv.Itoa(streamIDFromName(item.name))
		if group := strings.TrimSpace(resolvePreferredChannelGroup(item.channel)); group != "" {
			groupMap[mapped] = group
		}
	}
	return groupMap
}

func registerToken(tokenMap map[string]string, raw, mapped string) {
	t := normalizeEPGToken(raw)
	if t == "" {
		return
	}
	if existing, ok := tokenMap[t]; ok && existing != mapped {
		return
	}
	tokenMap[t] = mapped
}

func serveXCFilteredEPG(sp *proxy.StreamProxy, account *config.XCOutputAccount, w http.ResponseWriter, r *http.Request) {
	idMap := accountEPGIDMap(sp, account)
	if len(idMap) == 0 {
		logger.Warn("{handlers/xcoutput - serveXCFilteredEPG} Account %s has no resolvable EPG IDs, falling back to full EPG", account.Name)
		serveEPG(sp)(w, r)
		return
	}

	f, _, ok := sp.Cache.GetEPGFile("merged")
	if !ok {
		logger.Debug("{handlers/xcoutput - serveXCFilteredEPG} No merged EPG cache available, falling back to full EPG for account %s", account.Name)
		serveEPG(sp)(w, r)
		return
	}
	defer f.Close()

	raw, err := io.ReadAll(f)
	if err != nil {
		logger.Warn("{handlers/xcoutput - serveXCFilteredEPG} Failed reading merged EPG cache for account %s: %v", account.Name, err)
		serveEPG(sp)(w, r)
		return
	}

	filtered := filterXMLTVByIDMap(string(raw), idMap, accountEPGTokenMap(sp, account), accountEPGGroupMap(sp, account))
	payload := []byte(filtered)
	remainingTTL := sp.Cache.EPGRemainingTTL("merged")
	if remainingTTL <= 0 {
		remainingTTL = 3600
	}
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", remainingTTL))
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	_, _ = w.Write(payload)
	logger.Debug("{handlers/xcoutput - serveXCFilteredEPG} Served filtered EPG for account %s (%d mapped IDs)", account.Name, len(idMap))
}

var (
	xmltvChannelRe = regexp.MustCompile(`(?s)<channel\b[^>]*\bid="([^"]+)"[^>]*>.*?</channel>`)
	xmltvProgRe    = regexp.MustCompile(`(?s)<programme\b[^>]*\bchannel="([^"]+)"[^>]*>.*?</programme>`)
)

func filterXMLTVByIDMap(xml string, idMap map[string]string, tokenMap map[string]string, groupMap map[string]string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<tv generator-info-name="KPTV-Proxy">` + "\n")
	resolved := make(map[string]string)

	for _, m := range xmltvChannelRe.FindAllStringSubmatch(xml, -1) {
		if len(m) < 2 {
			continue
		}
		mapped, ok := idMap[m[1]]
		if !ok {
			for _, token := range extractChannelTokens(m[0]) {
				if candidate, found := tokenMap[token]; found {
					mapped = candidate
					ok = true
					break
				}
			}
		}
		if ok {
			resolved[m[1]] = mapped
			channelXML := strings.Replace(m[0], `id="`+m[1]+`"`, `id="`+mapped+`"`, 1)
			if grp := strings.TrimSpace(groupMap[mapped]); grp != "" {
				channelXML = injectChannelAttribute(channelXML, "kptv-group", grp)
			}
			b.WriteString(channelXML)
			b.WriteString("\n")
		}
	}
	for _, m := range xmltvProgRe.FindAllStringSubmatch(xml, -1) {
		if len(m) < 2 {
			continue
		}
		if mapped, ok := resolved[m[1]]; ok {
			b.WriteString(strings.Replace(m[0], `channel="`+m[1]+`"`, `channel="`+mapped+`"`, 1))
			b.WriteString("\n")
			continue
		}
		if mapped, ok := idMap[m[1]]; ok {
			b.WriteString(strings.Replace(m[0], `channel="`+m[1]+`"`, `channel="`+mapped+`"`, 1))
			b.WriteString("\n")
		}
	}
	b.WriteString(`</tv>`)
	return b.String()
}

func injectChannelAttribute(channelXML, attrName, attrValue string) string {
	if strings.Contains(channelXML, attrName+`="`) {
		return channelXML
	}
	if attrValue == "" {
		return channelXML
	}
	escaped := strings.ReplaceAll(strings.ReplaceAll(attrValue, "&", "&amp;"), `"`, "&quot;")
	if idx := strings.Index(channelXML, "<channel "); idx != -1 {
		if end := strings.Index(channelXML[idx:], ">"); end != -1 {
			pos := idx + end
			return channelXML[:pos] + fmt.Sprintf(` %s="%s"`, attrName, escaped) + channelXML[pos:]
		}
	}
	return channelXML
}

func normalizeEPGToken(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func extractChannelTokens(channelXML string) []string {
	tokens := make([]string, 0, 8)
	lcnRe := regexp.MustCompile(`(?s)<lcn>([^<]+)</lcn>`)
	displayRe := regexp.MustCompile(`(?s)<display-name[^>]*>([^<]+)</display-name>`)
	for _, m := range lcnRe.FindAllStringSubmatch(channelXML, -1) {
		if len(m) > 1 {
			t := normalizeEPGToken(m[1])
			if t != "" {
				tokens = append(tokens, t)
			}
		}
	}
	for _, m := range displayRe.FindAllStringSubmatch(channelXML, -1) {
		if len(m) > 1 {
			t := normalizeEPGToken(html.UnescapeString(m[1]))
			if t != "" {
				tokens = append(tokens, t)
			}
		}
	}
	return tokens
}

// BuildEPGMappingReport computes a per-account EPG ID alignment report.
func BuildEPGMappingReport(sp *proxy.StreamProxy, account *config.XCOutputAccount) EPGMappingReport {
	report := EPGMappingReport{
		MissingPlaylistIDs: make([]string, 0),
	}
	if account == nil {
		return report
	}
	report.Account = account.Name

	live := buildStreamList(sp, account, "live", "", account.Username, account.Password)
	report.LiveStreams = len(live)
	playlistIDs := make([]string, 0, len(live))
	for _, s := range live {
		id := strings.TrimSpace(s.EPGChannelID)
		if id != "" {
			playlistIDs = append(playlistIDs, id)
		}
	}
	report.PlaylistEPGIDs = len(playlistIDs)

	f, _, ok := sp.Cache.GetEPGFile("merged")
	if !ok {
		return report
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return report
	}
	filtered := filterXMLTVByIDMap(string(raw), accountEPGIDMap(sp, account), accountEPGTokenMap(sp, account), accountEPGGroupMap(sp, account))
	xmlIDs := make(map[string]struct{})
	for _, m := range xmltvChannelRe.FindAllStringSubmatch(filtered, -1) {
		if len(m) >= 2 {
			xmlIDs[m[1]] = struct{}{}
		}
	}
	report.XMLTVChannels = len(xmlIDs)
	report.XMLTVProgrammes = len(xmltvProgRe.FindAllStringSubmatch(filtered, -1))

	for _, id := range playlistIDs {
		if _, ok := xmlIDs[id]; ok {
			report.MatchedIDs++
		} else if len(report.MissingPlaylistIDs) < 20 {
			report.MissingPlaylistIDs = append(report.MissingPlaylistIDs, id)
		}
	}
	return report
}
