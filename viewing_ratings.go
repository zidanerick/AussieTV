package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/url"
	"strings"
	"time"
)

var ratings = []string{"G", "PG", "M", "MA15+", "R18+", "X18+"}

func ratingLevel(value string) int {
	value = strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(value)), " ", "")
	if value == "P" || value == "C" {
		value = "G"
	}
	for level, label := range ratings {
		if label == value {
			return level
		}
	}
	return -1
}

func validLimit(role, limit string) bool {
	if limit == "" {
		return role != roleChild
	}
	for _, label := range ratings {
		if label == limit {
			return true
		}
	}
	return false
}

func ratingAllowed(rating, limit string) bool {
	level := ratingLevel(rating)
	return level >= 0 && level <= ratingLevel(limit)
}

// A guide gap, unknown classification or overlapping blocked listing denies playback.
func viewingDeadline(ch Channel, limit string, now time.Time) (time.Time, bool) {
	var until time.Time
	for _, p := range ch.Programs {
		if p.Start <= now.Unix() && now.Unix() < p.End {
			if !ratingAllowed(p.Rating, limit) {
				return time.Time{}, false
			}
			end := time.Unix(p.End, 0)
			if until.IsZero() || end.Before(until) {
				until = end
			}
		}
	}
	if until.IsZero() {
		return time.Time{}, false
	}
	for _, p := range ch.Programs {
		start := time.Unix(p.Start, 0)
		if start.After(now) && start.Before(until) {
			until = start
		}
	}
	return until, true
}

type xmlTVRating struct {
	System string `xml:"system,attr"`
	Value  string `xml:"value"`
}

func australianRating(values []xmlTVRating) string {
	max := -1
	for _, v := range values {
		switch strings.ToLower(strings.TrimSpace(v.System)) {
		case "", "au", "australia", "acb", "oflc", "acma":
			if level := ratingLevel(v.Value); level > max {
				max = level
			}
		}
	}
	if max < 0 {
		return ""
	}
	return ratings[max]
}

func permittedGuide(data ChannelData, limit string, now time.Time) ChannelData {
	if limit == "" {
		return data
	}
	filtered := make([]Channel, 0, len(data.Channels))
	for _, ch := range data.Channels {
		_, ok := viewingDeadline(ch, limit, now)
		if !ok || ch.Stream == "" {
			continue
		}
		ch.Playback = "/hls?" + url.Values{"ch": {ch.ID}, "region": {data.Region}}.Encode()
		ch.Stream, ch.Official, ch.BrowserPlayer, ch.Headers = "", "", "", nil
		programs := make([]Program, 0, len(ch.Programs))
		for _, p := range ch.Programs {
			if ratingAllowed(p.Rating, limit) {
				programs = append(programs, p)
			}
		}
		ch.Programs = programs
		filtered = append(filtered, ch)
	}
	data.Channels = filtered
	return data
}

func mediaTokenCipher() cipher.AEAD {
	key := sha256.Sum256(append([]byte("aussietv ratings media token"), streamKey[:]...))
	block, _ := aes.NewCipher(key[:])
	aead, _ := cipher.NewGCM(block)
	return aead
}

func protectedPlaylistURL(id, region, remote string) string {
	aead := mediaTokenCipher()
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return ""
	}
	token := aead.Seal(nonce, nonce, []byte(remote), []byte(id+"\n"+region))
	return "/hls?" + url.Values{"ch": {id}, "region": {region}, "media": {base64.RawURLEncoding.EncodeToString(token)}}.Encode()
}

func openMediaToken(id, region, token string) string {
	aead := mediaTokenCipher()
	value, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(value) < aead.NonceSize() {
		return ""
	}
	n := aead.NonceSize()
	remote, err := aead.Open(nil, value[:n], value[n:], []byte(id+"\n"+region))
	if err != nil {
		return ""
	}
	return string(remote)
}
