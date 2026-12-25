package users

import (
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

const sessionCookieName = "kptv_session"

// RequireAuth wraps a handler, allowing access only to authenticated sessions
// or valid API tokens. Browser requests are redirected to /login, API requests
// get a 401 JSON response.
func RequireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isAuthenticated(r) {
			next(w, r)
			return
		}

		// API requests get a JSON 401
		if isAPIRequest(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "unauthorized",
			})
			return
		}

		// Browser requests get redirected to login
		http.Redirect(w, r, "/login", http.StatusFound)
	}
}

// RequireAuthWithPerm wraps a handler requiring both authentication and a
// specific permission. Only applies permission checks to token-based auth —
// session-based (admin) auth always has full access.
func RequireAuthWithPerm(perm int, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Check session first — full access
		if cookie, err := r.Cookie(sessionCookieName); err == nil {
			if GetSession(cookie.Value) != nil {
				next(w, r)
				return
			}
		}

		// Check API token with permission
		token := extractBearerToken(r)
		if token != "" {
			if checkTokenPermission(token, perm) {
				next(w, r)
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "unauthorized",
		})
	}
}

// isAuthenticated checks for a valid session cookie or bearer token.
func isAuthenticated(r *http.Request) bool {
	// Check session cookie
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		if GetSession(cookie.Value) != nil {
			return true
		}
	}

	// Check bearer token
	token := extractBearerToken(r)
	if token == "" {
		return false
	}

	return checkTokenPermission(token, PermRead)
}

// checkTokenPermission verifies a raw token string has the given permission.
func checkTokenPermission(rawToken string, perm int) bool {
	tokens, err := GetAllTokens()
	if err != nil {
		return false
	}

	// always iterate all tokens to prevent timing oracle on match position
	matched := false
	matchedPerms := 0
	for _, t := range tokens {
		match, err := VerifyPassword(rawToken, t.TokenHash)
		if err != nil {
			continue
		}
		if match {
			matched = true
			matchedPerms = t.Permissions
		}
	}

	if !matched {
		return false
	}
	return HasPermission(matchedPerms, perm)
}

// extractBearerToken pulls the token from the Authorization header.
func extractBearerToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return ""
	}
	return strings.TrimPrefix(header, "Bearer ")
}

// isAPIRequest returns true if the request is likely from an API client
// rather than a browser.
func isAPIRequest(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/") ||
		r.Header.Get("Accept") == "application/json" ||
		r.Header.Get("Content-Type") == "application/json"
}

// RequireLocalNetwork blocks requests from non-RFC1918 addresses.
func RequireLocalNetwork(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := realIP(r)
		if !isPrivateIP(ip) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// proxyNetwork is Docker's own networks, where NPM connects from.
var proxyNetwork = netip.MustParsePrefix("172.16.0.0/12")

// realIP returns the visitor's address. X-Forwarded-For counts only when NPM sent
// it, and only its last entry, which NPM adds: the rest comes from the visitor.
func realIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !proxyNetwork.Contains(peer.Unmap()) {
		return host
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	visitor, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1]))
	if err != nil {
		return host
	}
	return visitor.Unmap().WithZone("").String()
}

// isPrivateIP returns true if the IP is RFC1918 or localhost.
func isPrivateIP(ipStr string) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}

	privateRanges := []string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"127.0.0.0/8",
		"::1/128",
	}

	for _, cidr := range privateRanges {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			continue
		}
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
