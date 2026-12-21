package main

import (
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestRedactLogPathHidesSensitiveQueries(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/api/files/token123/preview", "/api/files/token123/preview"},
		{"/api/shares/abc?password=hunter2&page=2", "/api/shares/abc?password=[REDACTED]&page=2"},
		{"/api/files/abc/download?download_token=secret&x=1", "/api/files/abc/download?download_token=[REDACTED]&x=1"},
		{"/api/shares/abc?%70assword=secret", "/api/shares/abc?%70assword=[REDACTED]"},
		{"/api/files/abc?api_key=secret&preview_token=tok", "/api/files/abc?api_key=[REDACTED]&preview_token=[REDACTED]"},
	}
	for _, tc := range cases {
		if got := redactLogPath(tc.in); got != tc.want {
			t.Errorf("redactLogPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactingLogFormatterKeepsRequestLineUseful(t *testing.T) {
	line := redactingLogFormatter(gin.LogFormatterParams{
		TimeStamp:  time.Unix(0, 0),
		StatusCode: 200,
		Latency:    time.Millisecond,
		ClientIP:   "127.0.0.1",
		Method:     "GET",
		Path:       "/api/shares/abc?password=hunter2&page=2",
	})
	if strings.Contains(line, "hunter2") {
		t.Fatalf("formatter leaked the secret: %q", line)
	}
	if !strings.Contains(line, "password=[REDACTED]") || !strings.Contains(line, "page=2") {
		t.Fatalf("formatter lost useful query context: %q", line)
	}
}
