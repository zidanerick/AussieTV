package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"io"
	"net/http"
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

func applyIndexedRatings(reader io.Reader, data *ChannelData) error {
	type key struct {
		channel string
		start   int64
	}
	type listing struct {
		rating, title string
		end           int64
	}
	classifications := map[key]listing{}
	ids := map[string]bool{}
	for _, ch := range data.Channels {
		ids[ch.ID] = true
	}
	d := xml.NewDecoder(io.LimitReader(reader, 24<<20))
	for {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "programme" {
			continue
		}
		var p struct {
			Channel string        `xml:"channel,attr"`
			Start   string        `xml:"start,attr"`
			End     string        `xml:"stop,attr"`
			Ratings []xmlTVRating `xml:"rating"`
			Title   string        `xml:"title"`
		}
		if err := d.DecodeElement(&p, &start); err != nil {
			return err
		}
		if !ids[p.Channel] {
			continue
		}
		a, ea := parseProviderTime(p.Start)
		b, eb := parseProviderTime(p.End)
		if ea != nil || eb != nil || !b.After(a) {
			continue
		}
		k := key{p.Channel, a.Unix()}
		value := listing{australianRating(p.Ratings), strings.TrimSpace(p.Title), b.Unix()}
		if previous, exists := classifications[k]; exists && previous != value {
			value = listing{}
		}
		classifications[k] = value
	}
	for ci := range data.Channels {
		ch := &data.Channels[ci]
		for pi := range ch.Programs {
			p := &ch.Programs[pi]
			item := classifications[key{ch.ID, p.Start}]
			if item.rating != "" && strings.EqualFold(item.title, strings.TrimSpace(p.Title)) {
				p.Rating = item.rating
				if item.end < p.End {
					p.End = item.end
				}
			}
		}
	}
	return nil
}

func loadIndexedRatings(data *ChannelData) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceBase+data.Region+"/epg.xml", nil)
	if err != nil {
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		_ = applyIndexedRatings(resp.Body, data)
	}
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
		ch.Stream, ch.Official, ch.Headers = "", "", nil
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
