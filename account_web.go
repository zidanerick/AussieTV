package main

import (
	"context"
	"errors"
	"html/template"
	"maps"
	"net/http"
	"sort"
	"strings"
	"time"
)

type viewerContextKey struct{}

const sessionCookie = "aussietv_session"

func requestViewer(r *http.Request) viewerAccount {
	account, _ := r.Context().Value(viewerContextKey{}).(viewerAccount)
	return account
}

var accountPage = template.Must(template.ParseFS(assets, "static/accounts.html"))

type accountPageData struct {
	Login, Admin, Manage, Saved                  bool
	Account                                      viewerAccount
	Users, Parents                               []viewerAccount
	Ratings, SettingsRegions, SettingsTransports []string
	Settings                                     operatingSettings
	Error                                        string
}

func (c *dockerWebConfig) setSession(w http.ResponseWriter, token string, remember bool) {
	age := 0
	if token == "" {
		age = -1
	} else if remember {
		age = int(rememberedSessionLifetime / time.Second)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", MaxAge: age,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: c.origin.Scheme == "https"})
}

func (c *dockerWebConfig) renderAccounts(w http.ResponseWriter, r *http.Request, account viewerAccount, status int, message string) {
	page := accountPageData{Login: account.Name == "", Account: account, Admin: account.Role == roleAdmin,
		Manage: account.Role == roleAdmin || account.Role == roleParent, Saved: r.URL.Query().Get("saved") == "1", Ratings: ratings, Error: message, SettingsRegions: []string{"Melbourne", "Sydney", "Brisbane", "Adelaide", "Perth", "Hobart", "Canberra", "Darwin"}, SettingsTransports: []string{"redirect", "relay", "mpegts", "fast-tune"}}
	if !page.Login && !account.ChangePassword {
		c.accounts.mu.Lock()
		for _, target := range c.accounts.data.Users {
			if page.Admin && target.Role == roleParent {
				page.Parents = append(page.Parents, target)
			}
			if canManageAccount(account, target) {
				page.Users = append(page.Users, target)
			}
		}
		if c.accounts.data.Settings != nil {
			page.Settings = *c.accounts.data.Settings
		} else {
			page.Settings = environmentSettings()
		}
		c.accounts.mu.Unlock()
		sort.Slice(page.Parents, func(i, j int) bool { return page.Parents[i].Name < page.Parents[j].Name })
		sort.Slice(page.Users, func(i, j int) bool { return page.Users[i].Name < page.Users[j].Name })
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// A no-referrer policy can make browsers submit Origin: null for forms.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'")
	w.WriteHeader(status)
	_ = accountPage.Execute(w, page)
}

func (c *dockerWebConfig) handleAccountPage(w http.ResponseWriter, r *http.Request, actor viewerAccount, token string) {
	if r.Method == http.MethodGet {
		c.renderAccounts(w, r, actor, 200, "")
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Origin") != c.origin.String() {
		http.Error(w, "Invalid origin", 403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	form := r.PostForm
	if actor.Name == "" {
		remember := form.Get("remember") == "1"
		token, err := c.accounts.logIn(form.Get("name"), form.Get("password"), remember)
		if err != nil {
			c.renderAccounts(w, r, actor, 401, err.Error())
			return
		}
		c.setSession(w, token, remember)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	action := form.Get("action")
	if action == "logout" {
		if err := c.accounts.logOut(token); err != nil {
			c.renderAccounts(w, r, actor, http.StatusInternalServerError, "Could not clear the saved sign-in. Try signing out again")
			return
		}
		c.setSession(w, "", false)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if actor.ChangePassword && action != "password" {
		http.Error(w, "Change your temporary password first", 403)
		return
	}
	if action != "password" && actor.Role != roleAdmin && actor.Role != roleParent {
		http.Error(w, "Permission denied", 403)
		return
	}
	if action == "password" && (!passwordMatches(actor, form.Get("current")) || form.Get("password") == form.Get("current")) {
		c.renderAccounts(w, r, actor, 400, "Enter your current password and choose a different new password")
		return
	}
	var hash []byte
	if action == "password" || action == "create" || action == "reset" {
		var err error
		hash, err = hashAccountPassword(form.Get("password"))
		if err != nil {
			c.renderAccounts(w, r, actor, 400, err.Error())
			return
		}
	}
	var err error
	denied := errors.New("Permission denied")
	s := c.accounts
	s.mu.Lock()
	state := s.data
	state.Users = maps.Clone(s.data.Users)
	targetName := strings.ToLower(strings.TrimSpace(form.Get("name")))
	target, exists := state.Users[targetName]
	limit := form.Get("limit")
	if current, ok := s.sessionLocked(token); !ok || current.Name != actor.Name || string(state.Users[actor.Name].Hash) != string(actor.Hash) {
		err = denied
	} else if actor.ChangePassword && action != "password" {
		err = denied
	} else {
		switch action {
		case "password":
			actor.Hash, actor.ChangePassword = hash, false
			state.Users[actor.Name] = actor
		case "create":
			role := form.Get("role")
			parent := form.Get("parent")
			if actor.Role == roleParent {
				if role != "" && role != roleChild {
					err = denied
					break
				}
				role, parent = roleChild, actor.Name
			}
			if parent != "" && (role != roleChild || state.Users[parent].Role != roleParent) {
				err = errors.New("Only a child account can be assigned to a parent")
				break
			}
			if role != roleAdmin && role != roleParent && role != roleUser && role != roleChild {
				err = errors.New("Select a valid account role")
			} else if !accountName.MatchString(targetName) || exists || len(state.Users) >= 500 {
				err = errors.New("Choose an unused username with 1–40 letters, digits, dots, underscores or dashes")
			} else if !validLimit(role, limit) {
				err = errors.New("Choose a valid rating limit. Child accounts require a limit")
			} else {
				newAccount := viewerAccount{Name: targetName, Role: role, Limit: limit, Hash: hash, ChangePassword: true, Parent: parent}
				state.Users[targetName] = newAccount
			}
		case "rating":
			if !exists || !canManageAccount(actor, target) {
				err = denied
			} else if !validLimit(target.Role, limit) {
				err = errors.New("Choose a valid rating limit for this role")
			} else {
				target.Limit = limit
				state.Users[targetName] = target
			}
		case "reset":
			if !exists || target.Name == actor.Name || !canManageAccount(actor, target) {
				err = denied
			} else {
				target.Hash, target.ChangePassword = hash, true
				state.Users[targetName] = target
			}
		case "settings":
			if actor.Role != roleAdmin {
				err = denied
				break
			}
			region, transport := form.Get("region"), form.Get("transport")
			if safeRegion(region) != region || (transport != "redirect" && transport != "relay" && transport != "mpegts" && transport != "fast-tune") {
				err = errors.New("Choose a supported Jellyfin region and transport")
			} else {
				state.Settings = &operatingSettings{ExtraChannels: form.Get("extra") == "1", TeletextVideo: form.Get("teletext") == "1", FeedRegion: region, FeedTransport: transport}
			}
		default:
			err = denied
		}
	}
	revokeName, keepToken := "", ""
	if action == "password" {
		revokeName, keepToken = actor.Name, token
	} else if action == "reset" {
		revokeName = targetName
	}
	if err == nil {
		if revokeName != "" {
			state.Remembered = maps.Clone(state.Remembered)
			keepDigest := sessionDigest(keepToken)
			for key, session := range state.Remembered {
				if session.Name == revokeName && key != keepDigest {
					delete(state.Remembered, key)
				}
			}
		}
		if saveErr := s.save(state); saveErr != nil {
			err = errors.New("Could not save account data. Check that /data is writable")
		}
	}
	if err == nil && revokeName != "" {
		for key, session := range s.sessions {
			if session.Name == revokeName && key != keepToken {
				delete(s.sessions, key)
			}
		}
	}
	s.mu.Unlock()
	if err != nil {
		status := 400
		if err == denied {
			status = 403
		}
		c.renderAccounts(w, r, actor, status, err.Error())
		return
	}
	http.Redirect(w, r, "/accounts?saved=1", http.StatusSeeOther)
}

func (c *dockerWebConfig) withAccount(next http.Handler, w http.ResponseWriter, r *http.Request) {
	token := ""
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		token = cookie.Value
	}
	actor, authenticated := c.accounts.current(token)
	switch r.URL.Path {
	case "/login":
		if authenticated {
			http.Redirect(w, r, "/accounts", http.StatusSeeOther)
			return
		}
		c.handleAccountPage(w, r, viewerAccount{}, "")
		return
	case "/accounts":
		if !authenticated {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		c.handleAccountPage(w, r, actor, token)
		return
	}
	if !authenticated || actor.ChangePassword {
		if r.URL.Path == "/" {
			path := "/login"
			if authenticated {
				path = "/accounts"
			}
			http.Redirect(w, r, path, http.StatusSeeOther)
		} else {
			http.Error(w, "Sign in with an active account", http.StatusUnauthorized)
		}
		return
	}
	if actor.Limit != "" && strings.HasPrefix(r.URL.Path, "/teletext/") {
		http.NotFound(w, r)
		return
	}
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), viewerContextKey{}, actor)))
}
