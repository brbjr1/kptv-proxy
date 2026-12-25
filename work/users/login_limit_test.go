package users

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFakedHomeAddressIsRefused(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) {}
	for fwd, want := range map[string]int{
		"203.0.113.5":              http.StatusForbidden,
		"192.168.1.1, 203.0.113.5": http.StatusForbidden,
		"192.168.20.50":            http.StatusOK,
		"":                         http.StatusOK,
	} {
		r := httptest.NewRequest("GET", "/lineup.json", nil)
		r.RemoteAddr = "172.17.0.16:1234"
		if fwd != "" {
			r.Header.Set("X-Forwarded-For", fwd)
		}
		w := httptest.NewRecorder()
		RequireLocalNetwork(ok)(w, r)
		if w.Code != want {
			t.Errorf("X-Forwarded-For %q: got %d, want %d", fwd, w.Code, want)
		}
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
