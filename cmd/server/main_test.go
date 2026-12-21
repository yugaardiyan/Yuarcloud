package main

import (
	"net/http"
	"testing"
)

func TestRateLimitExempt(t *testing.T) {
	exempt := []struct{ method, path string }{
		{http.MethodPost, "/api/files/11111111-1111-1111-1111-111111111111/preview-token"},
		{http.MethodPost, "/api/files/upload"},
		{http.MethodPost, "/api/files/upload/chunked/init"},
		{http.MethodPost, "/api/files/tus"},
		{http.MethodPatch, "/api/files/tus/abc"},
		{http.MethodPost, "/api/shares/token/tus"},
		{http.MethodPatch, "/api/shares/token/tus/abc"},
		{http.MethodPost, "/api/shares/token/upload"},
		{http.MethodGet, "/api/files/abc/preview"},
		{http.MethodGet, "/api/shares/token/download"},
		{http.MethodGet, "/cloud"},
	}
	for _, tc := range exempt {
		if !rateLimitExempt(tc.method, tc.path) {
			t.Errorf("rateLimitExempt(%s, %s) = false, want true", tc.method, tc.path)
		}
	}

	counted := []struct{ method, path string }{
		{http.MethodPost, "/api/files/abc/download-token"},
		{http.MethodGet, "/api/files/photos"},
		{http.MethodGet, "/api/files/search"},
		{http.MethodGet, "/api/files"},
		{http.MethodGet, "/api/shares/token"},
		{http.MethodGet, "/api/shares/token/children"},
	}
	for _, tc := range counted {
		if rateLimitExempt(tc.method, tc.path) {
			t.Errorf("rateLimitExempt(%s, %s) = true, want false", tc.method, tc.path)
		}
	}
}
