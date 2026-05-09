package logging

import (
	"net/http"
	"testing"
)

func TestRedaction(t *testing.T) {
	l := New([]string{"Authorization", "x-goog-api-key"}, []string{"key", "access_token"})
	h := http.Header{"Authorization": {"Bearer secret"}, "X-Test": {"ok"}}
	redacted := l.RedactHeaderValues(h)
	if redacted.Get("Authorization") != Redacted {
		t.Fatalf("authorization not redacted: %q", redacted.Get("Authorization"))
	}
	if redacted.Get("X-Test") != "ok" {
		t.Fatalf("unexpected non-sensitive header redaction")
	}
	q := l.RedactQuery("key=secret&name=bob&access_token=t")
	if q != "access_token=%2A%2A%2Aredacted%2A%2A%2A&key=%2A%2A%2Aredacted%2A%2A%2A&name=bob" {
		t.Fatalf("unexpected query redaction: %s", q)
	}
}
