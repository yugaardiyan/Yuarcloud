package main

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// requestLogger writes the same access line as gin.Logger, but redacts
// credentials that some clients still send in query strings.
func requestLogger() gin.HandlerFunc {
	return gin.LoggerWithFormatter(redactingLogFormatter)
}

func redactingLogFormatter(param gin.LogFormatterParams) string {
	var statusColor, methodColor, resetColor string
	if param.IsOutputColor() {
		statusColor = param.StatusCodeColor()
		methodColor = param.MethodColor()
		resetColor = param.ResetColor()
	}
	if param.Latency > time.Minute {
		param.Latency = param.Latency.Truncate(time.Second)
	}
	return fmt.Sprintf("[GIN] %v |%s %3d %s| %13v | %15s |%s %-7s %s %#v\n%s",
		param.TimeStamp.Format("2006/01/02 - 15:04:05"),
		statusColor, param.StatusCode, resetColor,
		param.Latency,
		param.ClientIP,
		methodColor, param.Method, resetColor,
		redactLogPath(param.Path),
		param.ErrorMessage,
	)
}

func redactLogPath(path string) string {
	base, raw, found := strings.Cut(path, "?")
	if !found || raw == "" {
		return path
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		decoded, err := url.QueryUnescape(key)
		if err != nil {
			decoded = key
		}
		if sensitiveQueryKey(decoded) {
			parts[i] = key + "=[REDACTED]"
		}
	}
	return base + "?" + strings.Join(parts, "&")
}

func sensitiveQueryKey(key string) bool {
	key = strings.ToLower(key)
	return key == "key" ||
		key == "pwd" ||
		key == "sig" ||
		key == "signature" ||
		strings.Contains(key, "token") ||
		strings.Contains(key, "password") ||
		strings.Contains(key, "secret") ||
		strings.HasSuffix(key, "_key") ||
		strings.HasSuffix(key, "-key")
}
