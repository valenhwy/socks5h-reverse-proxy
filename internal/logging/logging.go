package logging

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const Redacted = "***redacted***"

type Logger struct {
	headers map[string]struct{}
	query   map[string]struct{}
	logger  *log.Logger
}

func New(redactHeaders, redactQuery []string) *Logger {
	return NewWithWriter(redactHeaders, redactQuery, os.Stdout)
}

func NewWithWriter(redactHeaders, redactQuery []string, w io.Writer) *Logger {
	h := map[string]struct{}{}
	for _, name := range redactHeaders {
		h[strings.ToLower(name)] = struct{}{}
	}
	q := map[string]struct{}{}
	for _, name := range redactQuery {
		q[strings.ToLower(name)] = struct{}{}
	}
	return &Logger{headers: h, query: q, logger: log.New(w, "", 0)}
}

func (l *Logger) Info(fields map[string]any) {
	l.write("info", fields)
}

func (l *Logger) Error(fields map[string]any) {
	l.write("error", fields)
}

func (l *Logger) write(level string, fields map[string]any) {
	if fields == nil {
		fields = map[string]any{}
	}
	fields["level"] = level
	fields["ts"] = time.Now().UTC().Format(time.RFC3339Nano)
	raw, err := json.Marshal(fields)
	if err != nil {
		l.logger.Printf(`{"level":"error","msg":"failed to encode log"}`)
		return
	}
	l.logger.Print(string(raw))
}

func (l *Logger) RedactHeaderValues(h http.Header) http.Header {
	out := h.Clone()
	for name := range out {
		if _, ok := l.headers[strings.ToLower(name)]; ok {
			out[name] = []string{Redacted}
		}
	}
	return out
}

func (l *Logger) RedactQuery(raw string) string {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return ""
	}
	for key := range values {
		if _, ok := l.query[strings.ToLower(key)]; ok {
			values.Set(key, Redacted)
		}
	}
	return values.Encode()
}

func (l *Logger) HeaderConfigured(headers map[string]string) map[string]string {
	out := make(map[string]string, len(headers))
	for key := range headers {
		if _, ok := l.headers[strings.ToLower(key)]; ok {
			out[key] = "configured"
		} else {
			out[key] = "configured"
		}
	}
	return out
}
