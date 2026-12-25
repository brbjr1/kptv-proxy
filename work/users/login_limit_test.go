package users

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFakedHomeAddressIsRefused(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {}
	const npm, lan, outside = "172.17.0.16:1234", "192.168.20.50:1234", "203.0.113.5:1234"
	for _, c := range []struct {
		peer, fwd string
		want      int
	}{
		{npm, "203.0.113.5", http.StatusForbidden},
		{npm, "192.168.1.1, 203.0.113.5", http.StatusForbidden},
		{npm, "192.168.20.50", http.StatusOK},
		{npm, "", http.StatusOK},
		{lan, "", http.StatusOK},
		{lan, "203.0.113.5", http.StatusOK},
		{outside, "192.168.1.1", http.StatusForbidden},
	} {
		r := httptest.NewRequest("GET", "/lineup.json", nil)
		r.RemoteAddr = c.peer
		if c.fwd != "" {
			r.Header.Set("X-Forwarded-For", c.fwd)
		}
		w := httptest.NewRecorder()
		RequireLocalNetwork(ok)(w, r)
		if w.Code != c.want {
			t.Errorf("from %s, X-Forwarded-For %q: got %d, want %d", c.peer, c.fwd, w.Code, c.want)
		}
	}
}

func TestIPv6VisitorsAreGroupedByNetwork(t *testing.T) {
	if limiterKey("2001:db8:1:2::1") != limiterKey("2001:db8:1:2:ffff::9") {
		t.Error("the same /64 should count as one visitor")
	}
	if limiterKey("2001:db8:1:2::1") == limiterKey("2001:db8:1:3::1") || limiterKey("203.0.113.5") != "203.0.113.5" {
		t.Error("other networks should count apart")
	}
}

func TestWrongPasswordsAreLimitedPerVisitor(t *testing.T) {
	for i := 0; i < loginMaxFailures; i++ {
		if !takeLoginAttempt("a") {
			t.Fatalf("attempt %d refused", i+1)
		}
	}
	if takeLoginAttempt("a") {
		t.Error("visitor a should have to wait")
	}
	if !takeLoginAttempt("b") {
		t.Error("visitor b should not wait for a")
	}
	clearLoginAttempts("a")
	if !takeLoginAttempt("a") {
		t.Error("a right password should clear the count")
	}
}
