package restream

import (
	"context"
	"kptv-proxy/work/config"
	"kptv-proxy/work/types"
	"net/url"
	"sync"
	"time"
)

// feedBusy is what StreamFromSource returns for bytes when the account had no free feed.
const feedBusy = -1

var (
	FeedWait = 10 * time.Second // how long a new channel waits for a free feed
	FeedRest = 4 * time.Second  // providers count a closed feed a little longer than we do
)

// feed is one connection to a provider account. Everybody who watches the channel shares it.
type feed struct {
	owner   *types.Restreamer
	clients int
	streams int       // running downloads: one, or none between two tries
	closed  bool      // the last client left: whoever comes now needs another feed
	until   time.Time // when a feed that nobody holds is free again
}

var (
	feedsMu sync.Mutex
	feeds   = map[string][]*feed{} // per provider account
)

// feedAccount is what the provider counts feeds by: several sources can use one login.
func feedAccount(s *config.SourceConfig) string {
	if u, err := url.Parse(s.URL); err == nil && s.Username != "" {
		return u.Host + " " + s.Username
	}
	return s.URL
}

// HoldFeed reserves a feed of the source's account for the channel, or shares the one it has, and waits
// for a free one if the account is at its limit. False: none came free. client is true for a viewer,
// false for the download itself; a channel keeps its feed as long as either is there, so nobody takes
// it while the channel reconnects.
func HoldFeed(ctx context.Context, owner *types.Restreamer, s *config.SourceConfig, client bool) (release func(), ok bool) {
	account := feedAccount(s)
	for deadline := time.Now().Add(FeedWait); ; {
		if f := takeFeed(account, owner, s.MaxConnections, client); f != nil {
			return func() { f.release(client) }, true
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func takeFeed(account string, owner *types.Restreamer, limit int, client bool) *feed {
	feedsMu.Lock()
	defer feedsMu.Unlock()
	var mine *feed
	var used []*feed
	for _, f := range feeds[account] {
		idle := f.clients+f.streams == 0
		if idle && time.Now().After(f.until) {
			continue
		}
		used = append(used, f)
		if f.owner == owner && !f.closed && !idle {
			mine = f
		}
	}
	if mine == nil && len(used) < limit {
		mine = &feed{owner: owner}
		used = append(used, mine)
	}
	feeds[account] = used
	if mine != nil && client {
		mine.clients++
	} else if mine != nil {
		mine.streams++
	}
	return mine
}

func (f *feed) release(client bool) {
	feedsMu.Lock()
	defer feedsMu.Unlock()
	if client {
		f.clients--
		// Jellyfin's grace and a switch of source keep the download running without clients
		f.closed = f.clients == 0 && !f.owner.Switching.Load() && f.owner.NoClientGraceUntilUnix.Load() <= time.Now().Unix()
	} else {
		f.streams--
	}
	if f.clients+f.streams == 0 {
		f.until = time.Now().Add(FeedRest)
	}
}
