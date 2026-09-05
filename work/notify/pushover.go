package notify

import (
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"kptv-proxy/work/logger"
)

const pushoverAPIURL = "https://api.pushover.net/1/messages.json"

type pushoverConfig struct {
	enabled bool
	token   string
	userKey string
}

func loadPushoverConfig() pushoverConfig {
	enabledRaw := strings.TrimSpace(os.Getenv("KPTV_PUSHOVER_ENABLED"))
	enabled := enabledRaw == "1" || strings.EqualFold(enabledRaw, "true") || strings.EqualFold(enabledRaw, "yes")
	return pushoverConfig{
		enabled: enabled,
		token:   strings.TrimSpace(os.Getenv("KPTV_PUSHOVER_TOKEN")),
		userKey: strings.TrimSpace(os.Getenv("KPTV_PUSHOVER_USER_KEY")),
	}
}

// SendAutoBlocked sends a Pushover notification when a stream is auto-blocked.
// It is intentionally fire-and-forget and should be called in a goroutine-safe context.
func SendAutoBlocked(channelName string, streamIndex int, sourceName string, failures int, maxFailures int) {
	cfg := loadPushoverConfig()
	if !cfg.enabled {
		return
	}
	if cfg.token == "" || cfg.userKey == "" {
		logger.Warn("{notify/pushover - SendAutoBlocked} Pushover enabled but token/user key missing")
		return
	}

	title := "KPTV: Stream Auto-Blocked"
	msg := "Channel: " + channelName +
		"\nStream Index: " + strconv.Itoa(streamIndex) +
		"\nSource: " + sourceName +
		"\nFailures: " + strconv.Itoa(failures) + "/" + strconv.Itoa(maxFailures)

	form := url.Values{}
	form.Set("token", cfg.token)
	form.Set("user", cfg.userKey)
	form.Set("title", title)
	form.Set("message", msg)
	form.Set("priority", "0")

	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.PostForm(pushoverAPIURL, form)
	if err != nil {
		logger.Error("{notify/pushover - SendAutoBlocked} Failed to send notification: %v", err)
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		logger.Warn("{notify/pushover - SendAutoBlocked} Non-2xx response: %d", resp.StatusCode)
		return
	}
	logger.Debug("{notify/pushover - SendAutoBlocked} Notification sent for channel %s stream %d", channelName, streamIndex)
}
