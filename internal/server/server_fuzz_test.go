package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// FuzzHandler sends arbitrary paths and query strings to the API and checks that:
//   - the handler never panics,
//   - client input never produces a 5xx,
//   - every 4xx/5xx under /api/ is a JSON object with an "error" string.
//
// Run: go test ./internal/server -run '^$' -fuzz FuzzHandler -fuzztime 30s
func FuzzHandler(f *testing.F) {
	for _, seed := range []struct{ path, query string }{
		{"cluster", ""},
		{"cluster", "view=default-only"},
		{"cluster", "view=Bad_Name"},
		{"nodes/n1", "view=missing"},
		{"nodes/../../etc/passwd", ""},
		{"nodes/n1/events", ""},
		{"namespaces/default/pods/web/logs", "tailLines=0"},
		{"namespaces/default/pods/web/logs", "tailLines=99999999999999999999&follow=true&previous=true"},
		{"namespaces/default/pods/web/logs", "container=%00&timestamps=true"},
		{"namespaces/default/pods/web/logs", "container=A_b&follow=true"},
		{"namespaces/a.b/pods/web/events", ""},
		{"nodes/node-1.example.com/events", ""},
		{"namespaces/%2e%2e/pods/web/events", ""},
		{"deployments", ""},
		{"deployments", "view=front-in-default"},
		{"deployments", "view=broken-deployments"},
		{"namespaces/default/deployments/web", ""},
		{"namespaces/default/deployments/web", "view=kube-system-only"},
		{"namespaces/default/deployments/Bad_Name", ""},
		{"namespaces/a.b/deployments/web", ""},
		{"namespaces/default/deployments/web/events", ""},
		{"namespaces/%2e%2e/deployments/web/events", ""},
		{"stream", ""},
		{"version", ""},
		{"views", "x=" + strings.Repeat("a", 300)},
	} {
		f.Add(seed.path, seed.query)
	}

	h := newTestServer(f, append(fixtures(), deploymentFixtures()...)...)

	f.Fuzz(func(t *testing.T, path, query string) {
		u, err := url.Parse("http://clusterview/api/" + path)
		if err != nil {
			return // not a request an HTTP server could receive
		}
		u.RawQuery = query

		// /api/stream (and log follow) only end when the client goes away.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://clusterview/", http.NoBody)
		req.URL = u
		req.RequestURI = u.RequestURI()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code >= 500 {
			t.Fatalf("%s?%s: status %d: %s", u.Path, query, rec.Code, rec.Body)
		}
		if rec.Code >= 400 && strings.HasPrefix(u.Path, "/api/") {
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("%s: error with content-type %q", u.Path, ct)
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s: error body is not JSON: %q", u.Path, rec.Body)
			}
			if _, ok := body["error"].(string); !ok {
				t.Fatalf("%s: error body has no error string: %q", u.Path, rec.Body)
			}
		}
	})
}
