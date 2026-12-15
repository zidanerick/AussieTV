package main

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

type dockerWebConfig struct {
	bind     string
	origin   *url.URL
	accounts *accountStore
}

func dockerWebConfigFromEnv(serverMode bool) (*dockerWebConfig, error) {
	bind := strings.TrimSpace(os.Getenv("AUSSIETV_WEB_BIND"))
	if bind == "" {
		return nil, nil
	}
	if !serverMode {
		return nil, errors.New("AUSSIETV_WEB_BIND requires AUSSIETV_MODE=server")
	}
	if _, port, err := net.SplitHostPort(bind); err != nil || port == "" || port == "0" {
		return nil, errors.New("AUSSIETV_WEB_BIND must be a fixed host:port")
	}
	u, err := url.Parse(strings.TrimSpace(os.Getenv("AUSSIETV_WEB_ORIGIN")))
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("AUSSIETV_WEB_ORIGIN must be the exact http(s) browser origin, without a trailing slash")
	}
	return &dockerWebConfig{bind: bind, origin: u}, nil
}

func (c *dockerWebConfig) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		// Never trust forwarded host or scheme headers.
		if !strings.EqualFold(r.Host, c.origin.Host) {
			http.Error(w, "Invalid web host", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != c.origin.String() {
			http.Error(w, "Invalid origin", http.StatusForbidden)
			return
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Cross-site request", http.StatusForbidden)
			return
		}
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if r.URL.Path == "/api/health" && r.Method == http.MethodGet && net.ParseIP(host).IsLoopback() {
			_, _ = w.Write([]byte("ok\n"))
			return
		}
		c.withAccount(http.HandlerFunc(c.authenticated(next)), w, r)
	})
}

func (c *dockerWebConfig) authenticated(next http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/heartbeat" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Read-only web UI", http.StatusMethodNotAllowed)
			return
		}
		// Explicit allow-list: no desktop management or playlist downloads.
		switch r.URL.Path {
		case "/api/health":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte("ok\n"))
			}
			return
		case "/":
			body, err := assets.ReadFile("static/index.html")
			if err != nil {
				http.Error(w, "Application asset missing", 500)
				return
			}
			body = bytes.Replace(body, []byte("</head>"), []byte("<style>a[href='/settings'],#quit,#playlist{display:none!important}</style></head>"), 1)
			body = bytes.Replace(body, []byte(`<a class="btn" href="/settings" target="_blank" rel="noopener">Settings</a>`), []byte(`<a class="btn" href="/accounts">Account</a>`), 1)
			if requestViewer(r).Limit != "" {
				body = bytes.Replace(body, []byte("</head>"), []byte("<style>#official{display:none!important}</style></head>"), 1)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.Method == http.MethodGet {
				_, _ = w.Write(body)
			}
			return
		case "/api/channels", "/api/artwork", "/api/logo", "/hls", "/app-icon.svg", "/aussietv-logo.svg", "/remote.js", "/favicon.ico", "/favicon-32.png", "/favicon-192.png", "/site.webmanifest", "/channel-logo-abc-news.svg", "/channel-logo-sbs.svg", "/channel-logo-sbs2.svg", "/channel-logo-sbs-world-movies.svg", "/channel-logo-sbs-food.svg", "/channel-logo-nitv.svg":
			if r.URL.Path == "/hls" {
				// Upstream media is not trusted to execute as same-origin HTML.
				w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
			}
			next.ServeHTTP(w, r)
		default:
			if strings.HasPrefix(r.URL.Path, "/teletext/") || strings.HasPrefix(r.URL.Path, "/ratings/") {
				next.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
		}
	}
}
