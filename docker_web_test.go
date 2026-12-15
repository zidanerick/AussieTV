package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func accountRequest(h http.Handler, method, path string, data url.Values, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://tv.example.test"+path, strings.NewReader(data.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAccountRolesAndPersistence(t *testing.T) {
	t.Setenv("AUSSIETV_WEB_BIND", "0.0.0.0:45781")
	t.Setenv("AUSSIETV_WEB_ORIGIN", "https://tv.example.test")
	cfg, err := dockerWebConfigFromEnv(true)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, initial, err := openAccounts(path)
	if err != nil || initial == "" {
		t.Fatalf("bootstrap password missing: %v", err)
	}
	cfg.accounts = store
	h := cfg.handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	origin := cfg.origin.String()
	testPassword := "example-password-123"
	login := func(name, password string) *http.Cookie {
		t.Helper()
		got := accountRequest(h, "POST", "/login", url.Values{"name": {name}, "password": {password}}, nil, origin)
		if got.Code != 303 {
			t.Fatalf("login %s: %d %s", name, got.Code, got.Body)
		}
		cookie := got.Result().Cookies()[0]
		if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
			t.Fatal("unsafe session cookie")
		}
		return cookie
	}
	post := func(cookie *http.Cookie, want int, fields ...string) {
		t.Helper()
		data := url.Values{}
		for i := 0; i < len(fields); i += 2 {
			data.Set(fields[i], fields[i+1])
		}
		w := accountRequest(h, "POST", "/accounts", data, cookie, origin)
		if w.Code != want {
			t.Fatalf("%s: status %d want %d (%s)", data.Get("action"), w.Code, want, w.Body)
		}
	}
	if w := accountRequest(h, "GET", "/login", nil, nil, origin); w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatal("login form must preserve the same-origin POST header")
	}
	admin := login("admin", initial)
	if w := accountRequest(h, "GET", "/api/channels", nil, admin, origin); w.Code != 401 {
		t.Fatal("temporary password accessed TV")
	}
	post(admin, 303, "action", "password", "current", initial, "password", testPassword)
	post(admin, 303, "action", "create", "name", "parent", "role", "parent", "password", testPassword)
	post(admin, 303, "action", "create", "name", "otherchild", "role", "child", "limit", "G", "password", testPassword)
	parent := login("parent", testPassword)
	post(parent, 303, "action", "password", "current", testPassword, "password", testPassword+"2")
	post(parent, 403, "action", "create", "name", "badadmin", "role", "admin", "password", testPassword)
	post(parent, 403, "action", "rating", "name", "otherchild", "limit", "M")
	post(parent, 403, "action", "settings", "region", "Sydney", "transport", "relay")
	post(parent, 303, "action", "create", "name", "child", "role", "child", "limit", "PG", "password", testPassword)
	post(parent, 400, "action", "rating", "name", "child", "limit", "")
	post(parent, 303, "action", "rating", "name", "child", "limit", "G")
	child := login("child", testPassword)
	post(child, 303, "action", "password", "current", testPassword, "password", testPassword+"3")
	post(child, 403, "action", "rating", "name", "child", "limit", "M")
	if w := accountRequest(h, "GET", "/teletext/pages", nil, child, origin); w.Code != 404 {
		t.Fatal("restricted account reached alternate guide")
	}
	post(parent, 303, "action", "reset", "name", "child", "password", testPassword+"4")
	if w := accountRequest(h, "GET", "/api/channels", nil, child, origin); w.Code != 401 {
		t.Fatal("reset did not revoke session")
	}
	if w := accountRequest(h, "POST", "/accounts", url.Values{"action": {"logout"}}, admin, ""); w.Code != 403 {
		t.Fatal("accepted mutation without Origin")
	}
	post(admin, 303, "action", "settings", "region", "Sydney", "transport", "relay", "extra", "1")

	got := accountRequest(h, "GET", "/accounts", nil, admin, origin)
	if got.Code != 200 || got.Header().Get("Referrer-Policy") != "same-origin" || !strings.Contains(got.Body.String(), "Save operating settings") {
		t.Fatal("admin form incomplete")
	}
	reopened, secret, err := openAccounts(path)
	if err != nil || secret != "" {
		t.Fatalf("accounts did not reopen: %v", err)
	}
	if c := reopened.data.Users["child"]; c.Parent != "parent" || c.Limit != "G" {
		t.Fatal("child scope or limit lost")
	}
	if prefs := reopened.data.Settings; prefs.FeedRegion != "Sydney" || !prefs.ExtraChannels {
		t.Fatal("settings lost")
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(raw), testPassword) || strings.Contains(string(raw), initial) {
		t.Fatal("plaintext credential on disk")
	}
}

func TestDockerWebRatingAssets(t *testing.T) {
	t.Setenv("AUSSIETV_WEB_BIND", "0.0.0.0:45781")
	t.Setenv("AUSSIETV_WEB_ORIGIN", "https://tv.example.test")
	cfg, err := dockerWebConfigFromEnv(true)
	if err != nil {
		t.Fatal(err)
	}
	cfg.accounts = &accountStore{data: accountData{Users: map[string]viewerAccount{"viewer": {Name: "viewer", Role: roleUser}}},
		sessions: map[string]loginSession{"test": {Name: "viewer", Expires: time.Now().Add(time.Minute)}}}
	handler := cfg.handler(http.HandlerFunc(serveAppAsset))
	cookie := &http.Cookie{Name: sessionCookie, Value: "test"}
	for _, name := range []string{"g", "pg", "m", "ma15", "r18", "x18"} {
		w := accountRequest(handler, "GET", "/ratings/"+name+".png", nil, cookie, cfg.origin.String())
		if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(w.Body.String(), "\x89PNG") {
			t.Fatalf("classification mark %s was not served as a PNG", name)
		}
	}
	w := accountRequest(handler, "GET", "/ratings/unknown.png", nil, cookie, cfg.origin.String())
	if w.Code != 404 {
		t.Fatalf("unknown classification mark returned %d", w.Code)
	}
}

func TestDockerWebConfigAndIsolation(t *testing.T) {
	t.Setenv("AUSSIETV_WEB_BIND", "0.0.0.0:45781")
	t.Setenv("AUSSIETV_WEB_ORIGIN", "https://tv.example.test")
	if _, err := dockerWebConfigFromEnv(false); err == nil {
		t.Fatal("desktop web bind accepted")
	}
	cfg, err := dockerWebConfigFromEnv(true)
	if err != nil {
		t.Fatal(err)
	}
	cfg.accounts = &accountStore{}
	h := cfg.handler(http.NotFoundHandler())
	for _, tt := range []struct {
		path, host, remote, origin, site string
		code                             int
	}{
		{"/", "tv.example.test", "192.0.2.1:456", "", "", 303},
		{"/api/health", "tv.example.test", "127.0.0.1:456", "", "", 200},
		{"/api/health", "tv.example.test", "192.0.2.1:456", "", "", 401},
		{"/api/channels", "evil.test", "192.0.2.1:456", "", "", 403},
		{"/api/channels", "tv.example.test", "192.0.2.1:456", "https://evil.test", "", 403},
		{"/hls", "tv.example.test", "192.0.2.1:456", "", "cross-site", 403},
	} {
		r := httptest.NewRequest("GET", "https://"+tt.host+tt.path, nil)
		r.RemoteAddr = tt.remote
		r.Header.Set("Origin", tt.origin)
		r.Header.Set("Sec-Fetch-Site", tt.site)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tt.code {
			t.Errorf("%s: got %d want %d", tt.path, w.Code, tt.code)
		}
	}
	t.Setenv("AUSSIETV_WEB_ORIGIN", "https://tv.example.test/path")
	if _, err := dockerWebConfigFromEnv(true); err == nil {
		t.Fatal("invalid origin accepted")
	}
	t.Setenv("AUSSIETV_WEB_BIND", "")
	if c, err := dockerWebConfigFromEnv(true); c != nil || err != nil {
		t.Fatal("feed-only mode changed")
	}
}

func TestAccountRememberedSignIn(t *testing.T) {
	t.Setenv("AUSSIETV_WEB_BIND", "0.0.0.0:45781")
	t.Setenv("AUSSIETV_WEB_ORIGIN", "https://tv.example.test")
	cfg, err := dockerWebConfigFromEnv(true)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, password, err := openAccounts(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.accounts = store
	handler := cfg.handler(http.NotFoundHandler())
	origin := cfg.origin.String()
	signIn := func(remember bool, password string) *http.Cookie {
		t.Helper()
		form := url.Values{"name": {"admin"}, "password": {password}}
		if remember {
			form.Set("remember", "1")
		}
		w := accountRequest(handler, "POST", "/login", form, nil, origin)
		if w.Code != 303 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("sign-in failed: %d", w.Code)
		}
		return w.Result().Cookies()[0]
	}
	restart := func() {
		t.Helper()
		store, _, err := openAccounts(path)
		if err != nil {
			t.Fatal(err)
		}
		cfg.accounts = store
	}
	status := func(cookie *http.Cookie, want int) {
		t.Helper()
		w := accountRequest(handler, "GET", "/accounts", nil, cookie, origin)
		if w.Code != want {
			t.Fatalf("account page returned %d, want %d", w.Code, want)
		}
	}
	ordinary, remembered := signIn(false, password), signIn(true, password)
	if ordinary.MaxAge != 0 || remembered.MaxAge != int(rememberedSessionLifetime/time.Second) {
		t.Fatal("incorrect cookie persistence")
	}
	if raw, err := os.ReadFile(path); err != nil || strings.Contains(string(raw), remembered.Value) {
		t.Fatal("raw remembered token was stored on disk")
	}
	restart()
	status(ordinary, 303)
	status(remembered, 200)

	other := signIn(true, password)
	nextPassword := "another-long-password-1234"
	w := accountRequest(handler, "POST", "/accounts", url.Values{
		"action": {"password"}, "current": {password}, "password": {nextPassword},
	}, remembered, origin)
	if w.Code != 303 {
		t.Fatalf("password change failed: %d", w.Code)
	}
	restart()
	status(remembered, 200)
	status(other, 303)

	expired := signIn(true, nextPassword)
	key := sessionDigest(expired.Value)
	session := cfg.accounts.data.Remembered[key]
	session.Expires = time.Now().Add(-time.Minute)
	cfg.accounts.data.Remembered[key] = session
	status(expired, 303)

	w = accountRequest(handler, "POST", "/accounts", url.Values{"action": {"logout"}}, remembered, origin)
	if w.Code != 303 || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("sign-out did not clear the cookie")
	}
	restart()
	status(remembered, 303)
}
