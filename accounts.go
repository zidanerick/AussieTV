package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	roleAdmin                 = "admin"
	roleParent                = "parent"
	roleUser                  = "user"
	roleChild                 = "child"
	regularSessionLifetime    = 12 * time.Hour
	rememberedSessionLifetime = 30 * 24 * time.Hour
)

var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,39}$`)

type viewerAccount struct {
	Name           string
	Role           string
	Parent         string
	Limit          string
	Hash           []byte
	ChangePassword bool
}

type operatingSettings struct {
	ExtraChannels bool
	TeletextVideo bool
	FeedRegion    string
	FeedTransport string
}

func environmentSettings() operatingSettings {
	transport := os.Getenv("AUSSIETV_JELLYFIN_STREAM_MODE")
	if transport == "" {
		transport = "redirect"
	}
	return operatingSettings{
		ExtraChannels: os.Getenv("AUSSIETV_EXTRA_AU_CHANNELS") == "1",
		TeletextVideo: os.Getenv("AUSSIETV_TELETEXT_VIDEO") == "1",
		FeedRegion:    safeRegion(os.Getenv("AUSSIETV_JELLYFIN_REGION")),
		FeedTransport: transport,
	}
}

type accountData struct {
	Users      map[string]viewerAccount
	Settings   *operatingSettings
	Remembered map[string]loginSession `json:",omitempty"`
}

type loginSession struct {
	Name    string
	Expires time.Time
}

type accountStore struct {
	mu        sync.Mutex
	path      string
	data      accountData
	sessions  map[string]loginSession
	attempts  []time.Time
	dummyHash []byte
}

func randomAccountSecret() (string, error) {
	var value [32]byte
	_, err := rand.Read(value[:])
	return base64.RawURLEncoding.EncodeToString(value[:]), err
}

func hashAccountPassword(password string) ([]byte, error) {
	if len(password) < 12 || len(password) > 72 {
		return nil, errors.New("Use a password between 12 and 72 bytes")
	}
	return bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
}

func openAccounts(path string) (*accountStore, string, error) {
	s := &accountStore{path: path, sessions: make(map[string]loginSession)}
	file, err := os.Open(path)
	if err == nil {
		defer file.Close()
		if err := json.NewDecoder(io.LimitReader(file, 4<<20)).Decode(&s.data); err != nil {
			return nil, "", fmt.Errorf("read account database: %w", err)
		}
		admin := false
		for name, account := range s.data.Users {
			if name != account.Name || !accountName.MatchString(name) {
				return nil, "", errors.New("invalid account database")
			}
			if _, err := bcrypt.Cost(account.Hash); err != nil {
				return nil, "", errors.New("invalid account password hash")
			}
			if account.Role == roleAdmin {
				admin = true
				s.dummyHash = account.Hash
			}
		}
		if !admin {
			return nil, "", errors.New("account database has no administrator")
		}
		return s, "", nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, "", err
	}
	name := "admin"
	initial, err := randomAccountSecret()
	if err != nil {
		return nil, "", err
	}
	hash, err := hashAccountPassword(initial)
	if err != nil {
		return nil, "", err
	}
	s.dummyHash = hash
	state := accountData{Users: map[string]viewerAccount{name: {Name: name, Role: roleAdmin, Hash: hash, ChangePassword: true}}}
	if err := s.write(state, true); err != nil {
		return nil, "", err
	}
	return s, initial, nil
}

// save is called under the store lock after startup. Publish changes only after the file is replaced.
func (s *accountStore) save(state accountData) error { return s.write(state, false) }

func (s *accountStore) write(state accountData, initial bool) error {
	file, err := os.CreateTemp(filepath.Dir(s.path), ".accounts-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(state)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		if initial {
			// A second process must never overwrite the first administrator.
			err = os.Link(file.Name(), s.path)
		} else {
			err = os.Rename(file.Name(), s.path)
		}
	}
	if err != nil {
		return err
	}
	s.data = state
	return nil
}

func (s *accountStore) logIn(name, password string, remember bool) (string, error) {
	now := time.Now()
	s.mu.Lock()
	for len(s.attempts) > 0 && now.Sub(s.attempts[0]) >= time.Minute {
		s.attempts = s.attempts[1:]
	}
	if len(s.attempts) >= 30 {
		s.mu.Unlock()
		return "", errors.New("Too many sign-in attempts. Try again in a minute")
	}
	s.attempts = append(s.attempts, now)
	account, exists := s.data.Users[strings.ToLower(strings.TrimSpace(name))]
	hash := s.dummyHash
	if exists {
		hash = account.Hash
	}
	s.mu.Unlock()
	if len(password) > 72 || bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || !exists {
		return "", errors.New("Invalid username or password")
	}
	token, err := randomAccountSecret()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if string(s.data.Users[account.Name].Hash) != string(account.Hash) {
		return "", errors.New("Please sign in again")
	}
	if remember {
		state := s.data
		state.Remembered = make(map[string]loginSession, len(s.data.Remembered)+1)
		for key, session := range s.data.Remembered {
			if now.Before(session.Expires) {
				state.Remembered[key] = session
			}
		}
		if len(state.Remembered) >= 1024 {
			return "", errors.New("Too many remembered sign-ins. Sign out of another device or sign in without this option")
		}
		state.Remembered[sessionDigest(token)] = loginSession{account.Name, now.Add(rememberedSessionLifetime)}
		if err := s.save(state); err != nil {
			return "", errors.New("Could not save the sign-in. Try signing in without this option")
		}
	} else {
		for key, session := range s.sessions {
			if !now.Before(session.Expires) {
				delete(s.sessions, key)
			}
		}
		if len(s.sessions) >= 1024 {
			return "", errors.New("Too many active sessions")
		}
		s.sessions[token] = loginSession{account.Name, now.Add(regularSessionLifetime)}
	}
	return token, nil
}

// Store only hashes of persistent bearer credentials on disk.
func sessionDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (s *accountStore) sessionLocked(token string) (loginSession, bool) {
	session, ok := s.sessions[token]
	if !ok && len(token) == 43 {
		session, ok = s.data.Remembered[sessionDigest(token)]
	}
	return session, ok && time.Now().Before(session.Expires)
}

func (s *accountStore) logOut(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
	key := sessionDigest(token)
	if _, ok := s.data.Remembered[key]; !ok {
		return nil
	}
	state := s.data
	state.Remembered = maps.Clone(state.Remembered)
	delete(state.Remembered, key)
	return s.save(state)
}

func (s *accountStore) current(token string) (viewerAccount, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessionLocked(token)
	if !ok {
		return viewerAccount{}, false
	}
	account, ok := s.data.Users[session.Name]
	return account, ok
}

func canManageAccount(actor, target viewerAccount) bool {
	return actor.Role == roleAdmin || (actor.Role == roleParent && target.Role == roleChild && target.Parent == actor.Name)
}

func passwordMatches(account viewerAccount, password string) bool {
	return len(password) <= 72 && bcrypt.CompareHashAndPassword(account.Hash, []byte(password)) == nil
}
