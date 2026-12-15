package main

import (
	"aussietv/teletext"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed static/* config/teletext.json
var assets embed.FS

const sourceBase = "https://i.mjh.nz/au/"
const version = "0.1.0-beta.1"

type Entry struct {
	Chno     any               `json:"chno,omitempty"`
	GuideID  string            `json:"epg_id"`
	Name     string            `json:"name"`
	Network  string            `json:"network"`
	Logo     string            `json:"logo"`
	Master   string            `json:"mjh_master"`
	Headers  map[string]string `json:"headers"`
	Programs [][]any           `json:"programs"`
}
type Program struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Title string `json:"title"`
	Rating string `json:"rating,omitempty"`
}
type Channel struct {
	guideID       string
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Number        string            `json:"number"`
	Network       string            `json:"network"`
	Category      string            `json:"category,omitempty"`
	Logo          string            `json:"logo,omitempty"`
	Playback      string            `json:"playback,omitempty"`
	BrowserPlayer string            `json:"browserPlayer,omitempty"`
	Stream        string            `json:"stream,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
	Official      string            `json:"official"`
	Programs      []Program         `json:"programs"`
}
type ChannelData struct {
	Region   string    `json:"region"`
	Updated  string    `json:"updated"`
	Source   string    `json:"source"`
	Warning  string    `json:"warning,omitempty"`
	Channels []Channel `json:"channels"`
}

var curated = []struct{ net, name, number string }{
	{"ABC", "ABC TV", "21"}, {"ABC", "ABC NEWS", "24"}, {"ABC", "ABC Kids", "22"}, {"ABC", "ABC Entertains", "23"}, {"ABC", "ABC Family", "22"},
	{"SBS", "SBS", "30"}, {"SBS", "SBS2", "31"}, {"SBS", "SBS World Movies", "32"}, {"SBS", "SBS Food", "33"}, {"SBS", "NITV", "34"},
	{"Seven", "Seven", "7"}, {"Seven", "7two", "72"}, {"Seven", "7mate", "73"}, {"Seven", "7flix", "76"},
	{"Nine", "Channel 9", "9"}, {"Nine", "9Gem", "92"}, {"Nine", "9Go!", "93"}, {"Nine", "9Life", "94"},
	{"Ten", "10", "10"}, {"Ten", "10 Drama", "12"}, {"Ten", "10 Comedy", "11"}, {"Ten", "Nickelodeon", "13"},
}
// Selected candidates are opt-in, use the existing index and never bypass DRM.
var extraAustralian = []struct{ net, name, number string }{
	{"Nine", "9Rush", "95"},
	{"Community", "Channel 31", "44"},
	{"Seven", "7NEWS Spotlight", "1209"},
	{"ABC", "ABC News in 90 Seconds", "1210"},
	{"", "Al Jazeera", "1202"},
	{"", "BBC News", "1200"},
	{"", "Bloomberg TV", "1207"},
	{"", "DW English", "1203"},
	{"SBS", "euronews", "1206"},
	{"SBS", "France 24", "1204"},
	{"Sky", "Sky News Now", "1201"},
	{"Seven", "Air Crash Investigations", "1101"},
	{"Seven", "Mythbusters", "1100"},
	{"Nine", "Taronga 24/7", "1410"},
	{"Seven", "A Country Practice", "1600"},
	{"Seven", "All Saints", "1601"},
	{"Seven", "Blue Heelers", "1602"},
	{"Seven", "Home and Away Classics", "1603"},
	{"Ten", "Adult Animation", "1502"},
	{"Nine", "BBC Comedy", "1500"},
	{"Nine", "9Crime", "1503"},
	{"Ten", "Rush", "1604"},
	{"Seven", "All-Star Cinema", "1507"},
	{"Ten", "Christmas Movies", "1700"},
	{"Ten", "Moviesphere", "1508"},
	{"Ten", "NickToons 90s", "1710"},
	{"Nine", "BBC Antiques Roadshow", "1720"},
	{"Nine", "BBC Food", "1509"},
	{"Nine", "BBC Home & Garden", "1510"},
	{"Seven", "Better Homes And Gardens", "1721"},
	{"Seven", "Bondi Vet", "1722"},
	{"Ten", "Big Brother Live Stream", "1730"},
	{"Ten", "10 Sport 2", "1301"},
	{"Seven", "Hockey One", "1306"},
}
var extraAustralianEnabled bool
func activeCurated() []struct{net,name,number string} {
	if !extraAustralianEnabled {return curated}
	return append(append([]struct{net,name,number string}{},curated...),extraAustralian...)
}
var regionAllowed = map[string]bool{"Melbourne": true, "Sydney": true, "Brisbane": true, "Adelaide": true, "Perth": true, "Hobart": true, "Canberra": true, "Darwin": true}
var official = map[string]string{
	"ABC":   "https://iview.abc.net.au/collection/959",
	"SBS":   "https://www.sbs.com.au/ondemand/live",
	"Seven": "https://7plus.com.au/live-tv",
	"Nine":  "https://www.9now.com.au/live/channel-9",
	"Ten":   "https://10.com.au/live",
	"Community": "https://www.c31.org.au/",
}
var client = &http.Client{Timeout: 24 * time.Second, Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment, MaxIdleConns: 50, MaxIdleConnsPerHost: 12, IdleConnTimeout: 65 * time.Second,
	TLSHandshakeTimeout: 12 * time.Second, ResponseHeaderTimeout: 20 * time.Second,
}}

// Each install's local HLS proxy only accepts the indexed channel's root URL,
// or URLs that the backend itself rewrote from an upstream HLS manifest.
var streamKey [32]byte

func init() {
	if _, err := rand.Read(streamKey[:]); err != nil {
		panic("cannot initialize the stream proxy secret: " + err.Error())
	}
}

func safeDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err != nil {
		return nil, err
	}
	// Do not permit DNS names to resolve to LAN, loopback or metadata targets.
	var dialer net.Dialer
	for _, target := range ips {
		ip := target.IP
		if !publicMediaIP(ip) {
			continue
		}
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		err = dialErr
	}
	if err == nil {
		err = errors.New("stream target resolves only to blocked IP addresses")
	}
	return nil, err
}

var mediaClient = &http.Client{Timeout: 0, CheckRedirect: func(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many stream redirects")
	}
	_, err := validateRemote(req.URL.String())
	return err
}, Transport: &http.Transport{
	// Avoid a system proxy bypassing the remote IP restrictions.
	DialContext: safeDial, MaxIdleConns: 80, MaxIdleConnsPerHost: 24,
	IdleConnTimeout: 45 * time.Second, TLSHandshakeTimeout: 12 * time.Second, ResponseHeaderTimeout: 25 * time.Second,
}}

func streamSignature(channelID, remote string) string {
	mac := hmac.New(sha256.New, streamKey[:])
	_, _ = io.WriteString(mac, channelID+"\n"+remote)
	return hex.EncodeToString(mac.Sum(nil))
}
func permittedStream(ch Channel, remote, signature string) bool {
	if ch.Stream != "" && remote == ch.Stream {
		return true
	}
	if signature == "" {
		return false
	}
	provided, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, streamKey[:])
	_, _ = io.WriteString(mac, ch.ID+"\n"+remote)
	return subtle.ConstantTimeCompare(mac.Sum(nil), provided) == 1
}

type cacheEntry struct {
	data ChannelData
	at   time.Time
}

var cacheMu sync.Mutex
var cache = map[string]cacheEntry{}
var refreshRunning = map[string]bool{}
var refreshAttempt = map[string]time.Time{}

var lastPing atomic.Int64
var hadPing atomic.Bool
var trayReady atomic.Bool
var server *http.Server
var uriRegexp = regexp.MustCompile(`URI="([^"]+)"`)

// The guide feed contains channel logos, but not programme images. For clearly
// identified TV series, look up the poster at TVmaze and show its attribution.
// An approximate/ambiguous result is intentionally treated as no artwork.
type Artwork struct {
	Poster string `json:"poster,omitempty"`
	Backdrop string `json:"backdrop,omitempty"`
	Credit string `json:"credit,omitempty"`
	Page   string `json:"page,omitempty"`
}
type artworkCacheEntry struct {
	Art Artwork
	At  time.Time
}

var artMu sync.Mutex
var artCache = make(map[string]artworkCacheEntry)
var seasonSuffix = regexp.MustCompile(`(?i)\s+(?:s\d{1,3}\s*(?:ep\.?|e)\s*\d+.*|season\s+\d+.*|series\s+\d+.*)$`)
var titlePunctuation = regexp.MustCompile(`[^\pL\pN]+`)
var titleYear = regexp.MustCompile(`\s+\(\d{4}\)$`)
var artworkClient = &http.Client{Timeout: 9 * time.Second}

func artworkTitle(raw string) string {
	title := strings.TrimSpace(raw)
	title = seasonSuffix.ReplaceAllString(title, "")
	title = titleYear.ReplaceAllString(title, "")
	title = strings.TrimSpace(title)
	// Live bulletin names frequently collide with scripted series names.
	low := strings.ToLower(title)
	if len([]rune(title)) < 4 || len([]rune(title)) > 95 ||
		strings.Contains(low, "news") || strings.Contains(low, "weather") ||
		strings.Contains(low, "live stream") || strings.Contains(low, "bulletin") ||
		strings.Contains(low, "sport update") || strings.HasPrefix(low, "national lottery") {
		return ""
	}
	return title
}
func canonicalTitle(s string) string {
	return strings.TrimSpace(titlePunctuation.ReplaceAllString(strings.ToLower(s), " "))
}
func trustedPosterURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() == "static.tvmaze.com" && u.User == nil
}
func trustedTVmazeURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() == "www.tvmaze.com" && u.User == nil
}
func lookupArtwork(title string) Artwork {
	// A single-search result can silently select one of several identically
	// named shows. Search all candidates and only accept one exact match.
	var empty Artwork
	req, err := http.NewRequest("GET", "https://api.tvmaze.com/search/shows?q="+url.QueryEscape(title), nil)
	if err != nil {
		return empty
	}
	req.Header.Set("User-Agent", "AussieTV/0.1.0-beta.1 (TVmaze artwork attribution)")
	response, err := pacedArtworkRequest(req)
	if err != nil {
		log.Printf("programme art lookup: %v", err)
		return empty
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return empty
	}
	var candidates []struct {
		Show struct {
			ID int `json:"id"`
			Name  string `json:"name"`
			URL   string `json:"url"`
			Image struct {
				Medium   string `json:"medium"`
				Original string `json:"original"`
			} `json:"image"`
		} `json:"show"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 512<<10)).Decode(&candidates); err != nil {
		return empty
	}
	var match *Artwork
	var showID int
	for _, candidate := range candidates {
		show := candidate.Show
		if canonicalTitle(show.Name) != canonicalTitle(title) {
			continue
		}
		// Even an exact name is ambiguous when the catalogue lists two shows.
		if match != nil {
			return empty
		}
		poster := show.Image.Medium
		if !trustedPosterURL(poster) && trustedPosterURL(show.Image.Original) {
			poster = show.Image.Original
		}
		art := Artwork{}
		if trustedPosterURL(poster) {
			art = Artwork{Poster: poster, Credit: "TVmaze"}
			if trustedTVmazeURL(show.URL) {
				art.Page = show.URL
			}
		}
		match = &art
		showID = show.ID
	}
	if match == nil {
		return empty
	}
	if showID > 0 && match.Poster != "" {
		match.Backdrop = lookupArtworkBackdrop(showID)
	}
	return *match
}

// These workers share the same cache as /api/artwork. An XMLTV HTTP request
// never waits for an image API call. Duplicate/missing titles have a bounded
// queue; lookups are paced below TVmaze's published unauthenticated limit.
var artworkBackground = struct {
	sync.Mutex
	once    sync.Once
	pending map[string]bool
	queue   chan string
}{pending: make(map[string]bool), queue: make(chan string, 128)}

func artworkCacheIsFresh(entry artworkCacheEntry) bool {
	ttl := 12 * time.Hour
	// Negative and transient API failures should be retried sooner.
	if entry.Art.Poster == "" {
		ttl = 30 * time.Minute
	}
	return time.Since(entry.At) < ttl
}

func cachedProgrammeArtwork(title string) (string, bool) {
	clean := artworkTitle(title)
	if clean == "" {
		return "", false
	}
	key := canonicalTitle(clean)
	artMu.Lock()
	entry, found := artCache[key]
	artMu.Unlock()
	if !found || !artworkCacheIsFresh(entry) {
		return "", false
	}
	if !trustedPosterURL(entry.Art.Poster) {
		return "", true
	} // cached miss
	return entry.Art.Poster, true
}

func scheduleProgrammeArtwork(channels []Channel) {
	seen := make(map[string]bool)
	for _, programme := range prioritizedArtworkProgrammes(channels) {
			clean := artworkTitle(programme.Title)
			if clean == "" {
				continue
			}
			key := canonicalTitle(clean)
			if seen[key] {
				continue
			}
			seen[key] = true
			if _, cached := cachedProgrammeArtwork(clean); cached {
				continue
			}
			artworkBackground.Lock()
			if artworkBackground.pending[key] {
				artworkBackground.Unlock()
				continue
			}
			artworkBackground.pending[key] = true
			select {
			case artworkBackground.queue <- clean:
			default:
				delete(artworkBackground.pending, key)
			}
			artworkBackground.Unlock()
	}
	artworkBackground.once.Do(func() {
				for i := 0; i < 2; i++ {
			go func() {
				for title := range artworkBackground.queue {
					key := canonicalTitle(title)
					// A concurrent browser lookup might have populated it.
					if _, exists := cachedProgrammeArtwork(title); !exists {
						result := lookupArtwork(title)
						storeArtworkCacheEntry(key, result)
					}
					artworkBackground.Lock()
					delete(artworkBackground.pending, key)
					artworkBackground.Unlock()
				}
			}()
		}
	})
}

func artworkQueueStats() (posters int, misses int, pending int) {
	artMu.Lock()
	for _, entry := range artCache {
		if !artworkCacheIsFresh(entry) {
			continue
		}
		if trustedPosterURL(entry.Art.Poster) {
			posters++
		} else {
			misses++
		}
	}
	artMu.Unlock()
	artworkBackground.Lock()
	pending = len(artworkBackground.pending)
	artworkBackground.Unlock()
	return
}

func artworkHandler(w http.ResponseWriter, r *http.Request) {
	title := artworkTitle(r.URL.Query().Get("title"))
	if title == "" {
		jsonResponse(w, Artwork{})
		return
	}
	key := canonicalTitle(title)
	artMu.Lock()
	cached, exists := artCache[key]
	artMu.Unlock()
	if exists && artworkCacheIsFresh(cached) {
		jsonResponse(w, cached.Art)
		return
	}
	result := lookupArtwork(title)
	storeArtworkCacheEntry(key, result)
	jsonResponse(w, result)
}

func safeRegion(v string) string {
	if regionAllowed[v] {
		return v
	}
	return "Melbourne"
}
func loadChannels(region string) ChannelData {
	data := appendProviderChannels(loadAustralianChannels(region))
	if extraAustralianEnabled {
		channels := make([]Channel, len(data.Channels))
		for i, ch := range data.Channels {
			channels[i] = channelWithSupplementalGuide(ch)
		}
		data.Channels = channels
	}
	return data
}
func loadAustralianChannels(region string) ChannelData {
	region = safeRegion(region)
	cacheMu.Lock()
	old, ok := cache[region]
	if ok {
		if time.Since(old.at) >= 20*time.Minute && !refreshRunning[region] && time.Since(refreshAttempt[region]) > time.Minute {
			refreshRunning[region] = true
			refreshAttempt[region] = time.Now()
			go func() {
				defer func() {
					cacheMu.Lock()
					refreshRunning[region] = false
					cacheMu.Unlock()
				}()
				// Work outside cacheMu. A failing upstream must not stall tuning.
				_ = fetchChannels(region, old, true)
			}()
		}
		cacheMu.Unlock()
		return old.data
	}
	cacheMu.Unlock()
	return fetchChannels(region, cacheEntry{}, false)
}

func fetchChannels(region string, old cacheEntry, hasOld bool) ChannelData {
	req, _ := http.NewRequest("GET", sourceBase+region+"/tv.json", nil)
	req.Header.Set("User-Agent", "AussieTV/"+version+" (+personal local player)")
	response, err := client.Do(req)
	if err == nil && response.StatusCode != 200 {
		err = fmt.Errorf("EPG server HTTP %d", response.StatusCode)
		response.Body.Close()
	}
	if err == nil {
		defer response.Body.Close()
		var entries map[string]Entry
		err = json.NewDecoder(io.LimitReader(response.Body, 6<<20)).Decode(&entries)
		if err == nil {
			data := makeData(entries, region)
			if len(data.Channels) > 0 {
				loadIndexedGuide(&data)
				cacheMu.Lock()
				cache[region] = cacheEntry{data: data, at: time.Now()}
				cacheMu.Unlock()
				saveOffline(region, data)
				return data
			}
			err = errors.New("no recognised channels returned")
		}
	}
	if hasOld {
		old.data.Warning = "Guide refresh unavailable; using cached listings. Streaming may still work."
		return old.data
	}
	if offline, loaderr := loadOffline(region); loaderr == nil {
		// Never resurrect unselected entries or disabled expansion from disk.
		filtered:=make([]Channel,0,len(offline.Channels))
		for _,ch:=range offline.Channels {
			for _,spec:=range activeCurated() {
				if ch.Name==spec.name && ch.Number==spec.number && (ch.Network==spec.net || (spec.net=="" && ch.Network=="International")) {
					if category:=expandedCategory(ch);category!="" {
						if !providerURL(ch.Stream,true) {break}
						ch.Category=category
						ch.Headers=nil
						if ch.Network=="" {ch.Network="International"}
					}
					filtered=append(filtered,ch);break
				}
			}
		}
		offline.Channels=filtered
		offline.Warning = "Guide offline; displaying last saved channel data."
		return offline
	}
	data := fallback(region)
	data.Warning = "Could not retrieve live guide; channel lineup and stream links are unverified fallbacks."
	if err != nil {
		log.Printf("EPG refresh error: %v", err)
	}
	return data
}

// Only preserve safe provider HTTP headers for indexed channels. Never accept
// arbitrary upstream-supplied Host, Authorization, cookies, or proxy headers.
func providerHeaders(headers map[string]string) map[string]string {
	out := map[string]string{}
	ua := strings.TrimSpace(headers["user-agent"])
	if ua != "" && len(ua) <= 256 && printableHeaderValue(ua) {
		out["user-agent"] = ua
	}
	referer := strings.TrimSpace(headers["referer"])
	if referer != "" && len(referer) <= 1024 && printableHeaderValue(referer) {
		if _, err := validateRemote(referer); err == nil {
			out["referer"] = referer
		}
	}
	return out
}
func printableHeaderValue(s string) bool {
	for _, c := range s {
		if c < 32 || c > 126 {
			return false
		}
	}
	return true
}
func setProviderRequestHeaders(req *http.Request, ch Channel) {
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	req.Header.Set("Accept", "*/*")
	for k, v := range providerHeaders(ch.Headers) {
		switch k {
		case "user-agent":
			req.Header.Set("User-Agent", v)
		case "referer":
			req.Header.Set("Referer", v)
		}
	}
}

func makeData(entries map[string]Entry, region string) ChannelData {
	result := ChannelData{Region: region, Updated: time.Now().Format(time.RFC3339), Source: sourceBase + region + "/tv.json", Channels: []Channel{}}
	for _, spec := range activeCurated() {
		var id string
		var entry Entry
		for k, e := range entries {
			if e.Network == spec.net && e.Name == spec.name {
				// Exact match only; use stable ordering if the index contains duplicates.
				if id == "" || k < id { id = k; entry = e }
			}
		}
		if id == "" {
			continue
		}
		ch := Channel{ID: id, guideID: entry.GuideID, Name: entry.Name, Number: spec.number, Network: entry.Network, Logo: entry.Logo, Stream: entry.Master, Headers: providerHeaders(entry.Headers), Official: official[spec.net], Programs: []Program{}}
		if category := expandedCategory(ch); category != "" {
			// No provider-supplied device impersonation headers or credentials.
			if !providerURL(ch.Stream,true) {continue}
			ch.Headers=nil
			ch.Category=category
			if ch.Network=="" {ch.Network="International"}
		}
		var points []Program
		for _, p := range entry.Programs {
			if len(p) < 2 {
				continue
			}
			start, ok := p[0].(float64)
			title, ok2 := p[1].(string)
			if ok && ok2 {
				points = append(points, Program{Start: int64(start), Title: title})
			}
		}
		sort.Slice(points, func(i, j int) bool { return points[i].Start < points[j].Start })
		for i := range points {
			if i+1 < len(points) {
				points[i].End = points[i+1].Start
			} else {
				points[i].End = points[i].Start + 3600
			}
		}
		ch.Programs = points
		result.Channels = append(result.Channels, ch)
	}
	return result
}
func fallback(region string) ChannelData {
	data := ChannelData{Region: region, Updated: "", Source: "Offline fallback", Channels: []Channel{}}
	for _, c := range curated {
		data.Channels = append(data.Channels, Channel{ID: "fallback-" + strings.ReplaceAll(strings.ToLower(c.net+"-"+c.name), " ", "-"), Name: c.name, Number: c.number, Network: c.net, Official: official[c.net], Programs: []Program{}})
	}
	return data
}
func cachePath(region string) string {
	base, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "AussieTV", region+".json")
}
func saveOffline(region string, data ChannelData) {
	path := cachePath(region)
	if path == "" {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	b, err := json.Marshal(data)
	if err == nil {
		_ = os.WriteFile(path, b, 0600)
	}
}
func loadOffline(region string) (ChannelData, error) {
	var d ChannelData
	b, err := os.ReadFile(cachePath(region))
	if err != nil {
		return d, err
	}
	err = json.Unmarshal(b, &d)
	return d, err
}
func jsonResponse(w http.ResponseWriter, val any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(val)
}
func markPing() { hadPing.Store(true); lastPing.Store(time.Now().Unix()) }
func playlistURL(chID, remote string) string {
	return "/hls?ch=" + url.QueryEscape(chID) + "&u=" + url.QueryEscape(remote) + "&sig=" + streamSignature(chID, remote)
}
func validateRemote(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || (u.Port() != "" && u.Port() != "80" && u.Port() != "443") {
		return nil, errors.New("invalid stream address")
	}
	h := strings.ToLower(u.Hostname())
	if localMediaHost(h) {
		return nil, errors.New("blocked local address")
	}
	if ip := net.ParseIP(h); ip != nil && !publicMediaIP(ip) {
		return nil, errors.New("blocked private address")
	}
	return u, nil
}
func hlsHandler(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	raw, id, region := query.Get("u"), query.Get("ch"), query.Get("region")
	limit := requestViewer(r).Limit
	if limit != "" && (region == "" || safeRegion(region) != region || raw != "") {
		http.Error(w, "Viewing limit", 403)
		return
	}
	// A channel ID from the current source is required; arbitrary local HTTP proxying is not supported.
	var found *Channel
	cacheMu.Lock()
	for cacheRegion, v := range cache {
		if limit != "" && cacheRegion != region {
			continue
		}
		for i := range v.data.Channels {
			if v.data.Channels[i].ID == id {
				c := v.data.Channels[i]
				found = &c
				break
			}
		}
		if found != nil {
			break
		}
	}
	cacheMu.Unlock()
	if found == nil {
		if ch, ok := externalProviderChannel(id); ok {
			found = &ch
		}
	}
	if found == nil {
		http.Error(w, "Refresh channel listings and try again", 404)
		return
	}
	ctx := r.Context()
	rewrite := func(target string) string { return playlistURL(id, target) }
	if limit != "" {
		deadline, allowed := viewingDeadline(channelWithSupplementalGuide(*found), limit, time.Now())
		if !allowed {
			http.Error(w, "Viewing limit", 403)
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
		if token := query.Get("media"); token != "" {
			raw = openMediaToken(id, region, token)
		} else {
			raw = found.Stream
		}
		rewrite = func(target string) string { return protectedPlaylistURL(id, region, target) }
	} else if !permittedStream(*found, raw, query.Get("sig")) {
		http.Error(w, "Stream address not authorised for this channel", 403)
		return
	}
	u, err := validateRemote(raw)
	if err != nil {
		http.Error(w, "Invalid stream address", 400)
		return
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		http.Error(w, "Invalid stream", 400)
		return
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
	req.Header.Set("Accept", "*/*")
	// The third-party index may request a client signature for legacy feeds.
	if r.URL.Query().Get("ua") == "source" {
		req.Header.Set("User-Agent", "otg/1.6 (AppleTv Apple TV 4; tvOS16.0; appletv.client)")
	}
	if h := r.Header.Get("Range"); h != "" {
		req.Header.Set("Range", h)
	}
	resp, err := mediaClient.Do(req)
	if err != nil {
		log.Print("stream request failed (network or provider restriction)")
		http.Error(w, "Stream unavailable (network or provider restriction)", 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		http.Error(w, fmt.Sprintf("Stream source returned HTTP %d", resp.StatusCode), 502)
		return
	}
	finalURL := resp.Request.URL
	typ := strings.ToLower(resp.Header.Get("Content-Type"))
	isM3U := strings.HasSuffix(strings.ToLower(finalURL.Path), ".m3u8") || strings.Contains(typ, "mpegurl") || strings.HasSuffix(strings.ToLower(u.Path), ".m3u8")
	if isM3U {
		body, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
		if err != nil {
			http.Error(w, "Cannot read stream manifest", 502)
			return
		}
		if !strings.HasPrefix(string(body), "#EXTM3U") {
			http.Error(w, "Provider did not return an HLS playlist", 502)
			return
		}
		lines := strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n")
		for i, line := range lines {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#EXT-X-KEY") || strings.HasPrefix(line, "#EXT-X-SESSION-KEY") {
				if err := validateHLSKeyTag(line, finalURL); err != nil {
					reason := hlsFailureReason(err)
					recordTuneDetail(id, "web-manifest", 415, 0, 0, resp.StatusCode, reason)
					http.Error(w, "Unsupported HLS key format or encryption; use the official player", 415)
					return
				}
			}
			if line != "" && !strings.HasPrefix(line, "#") {
				target, er := finalURL.Parse(line)
				if er == nil {
					lines[i] = rewrite(target.String())
				}
			} else if strings.Contains(line, "URI=\"") {
				lines[i] = uriRegexp.ReplaceAllStringFunc(line, func(s string) string {
					parts := uriRegexp.FindStringSubmatch(s)
					if len(parts) < 2 {
						return s
					}
					resolved, er := finalURL.Parse(parts[1])
					if er != nil {
						return s
					}
					return "URI=\"" + rewrite(resolved.String()) + "\""
				})
			}
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, strings.Join(lines, "\n"))
		return
	}
	for _, key := range []string{"Content-Type", "Content-Range", "Accept-Ranges"} {
		if h := resp.Header.Get(key); h != "" {
			w.Header().Set(key, h)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func heartbeatWatch() {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for range t.C {
		if hadPing.Load() && time.Now().Unix()-lastPing.Load() > 150 {
			log.Print("No player window heartbeat; stopping server")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = server.Shutdown(ctx)
			cancel()
			return
		}
	}
}

// openBrowser always delegates to the OS default URL handler on Windows.
// The GUI and Settings pages both use the same default browser.
func openBrowser(addr string) error {
	if os.Getenv("AUSSIE_TV_NO_BROWSER") == "1" {
		log.Print("Automatic browser launch disabled for testing")
		return nil
	}
	if runtime.GOOS == "windows" {
		if err := openWindowsDefaultBrowser(addr); err != nil {
			return fmt.Errorf("open default Windows browser: %w", err)
		}
		log.Printf("Requested Windows default browser: %s", addr)
		return nil
	}
	for _, name := range []string{"xdg-open", "open"} {
		if bin, err := exec.LookPath(name); err == nil {
			if err := exec.Command(bin, addr).Start(); err == nil {
				return nil
			}
		}
	}
	return fmt.Errorf("no browser opener found; manually visit %s", addr)
}

func prepareLogging() {
	if os.Getenv("AUSSIETV_MODE") == "server" {
		log.SetOutput(os.Stdout)
		log.SetFlags(log.LstdFlags | log.Lshortfile)
		return
	}
	path := ""
	if base, err := os.UserCacheDir(); err == nil {
		path = filepath.Join(base, "AussieTV", "startup.log")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			path = ""
		}
	}
	if path != "" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err == nil {
			if runtime.GOOS == "windows" && os.Getenv("AUSSIETV_DIAGNOSTICS") != "1" {
				log.SetOutput(f)
			} else {
				log.SetOutput(io.MultiWriter(os.Stdout, f))
				fmt.Printf("AussieTV startup log: %s\n", path)
			}
		} else {
			fmt.Fprintf(os.Stderr, "Cannot write log %s: %v\n", path, err)
		}
	}
	log.SetFlags(log.LstdFlags | log.Lshortfile)
}
func startupFailure(err error) {
	log.Printf("STARTUP FAILED: %v", err)
	fmt.Fprintln(os.Stderr, "AussieTV couldn't start. The error is above.")
	if runtime.GOOS == "windows" {
		nativeAlert("AussieTV failed to start", err.Error()+"\nSee %LOCALAPPDATA%\\AussieTV\\startup.log")
	}
	os.Exit(1)
}

// serveAppAsset has an allow-list: the local service must not expose arbitrary
// paths from the embedded filesystem or disk. The browser icon works offline.
func serveAppAsset(w http.ResponseWriter, r *http.Request) {
	var path, mime string
	switch r.URL.Path {
	case "/":
		path, mime = "static/index.html", "text/html; charset=utf-8"
	case "/settings":
		path, mime = "static/settings.html", "text/html; charset=utf-8"
	case "/app-icon.svg":
		path, mime = "static/app-icon.svg", "image/svg+xml"
	case "/aussietv-logo.svg":
		path, mime = "static/aussietv-logo.svg", "image/svg+xml"
	case "/ratings/g.png", "/ratings/pg.png", "/ratings/m.png", "/ratings/ma15.png", "/ratings/r18.png", "/ratings/x18.png":
		path, mime = "static"+r.URL.Path, "image/png"
	case "/favicon-32.png":
		path, mime = "static/favicon-32.png", "image/png"
	case "/favicon-192.png":
		path, mime = "static/favicon-192.png", "image/png"
	case "/favicon.ico":
		path, mime = "static/favicon.ico", "image/x-icon"
	case "/site.webmanifest":
		path, mime = "static/site.webmanifest", "application/manifest+json"
	case "/remote.js":
		path, mime = "static/remote.js", "application/javascript"
	case "/channel-logo-abc-news.svg", "/channel-logo-sbs.svg", "/channel-logo-sbs2.svg",
		"/channel-logo-sbs-world-movies.svg", "/channel-logo-sbs-food.svg", "/channel-logo-nitv.svg":
		path, mime = "static"+r.URL.Path, "image/svg+xml"
	default:
		http.NotFound(w, r)
		return
	}
	body, err := assets.ReadFile(path)
	if err != nil {
		http.Error(w, "Application asset missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", mime)
	if path == "static/index.html" || path == "static/settings.html" {
		w.Header().Set("Cache-Control", "no-store")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}
	_, _ = w.Write(body)
}

var teletextService *teletext.Service

func initTeletext() error {
	b, err := assets.ReadFile("config/teletext.json")
	if err != nil {
		return err
	}
	configPath := os.Getenv("AUSSIETV_TELETEXT_CONFIG")
	if configPath == "" {
		if exe, e := os.Executable(); e == nil {
			candidate := filepath.Join(filepath.Dir(exe), "teletext.json")
			if _, e := os.Stat(candidate); e == nil {
				configPath = candidate
			}
		}
	}
	if configPath != "" {
		b, err = os.ReadFile(configPath)
		if err != nil {
			return fmt.Errorf("load teletext page map: %w", err)
		}
	}
	cfg, err := teletext.LoadConfig(b)
	if err != nil {
		return err
	}
	teletextService = teletext.New(cfg, func(region string) []teletext.Channel {
		data := loadChannels(region)
		result := make([]teletext.Channel, 0, len(data.Channels))
		for _, ch := range data.Channels {
			row := teletext.Channel{Name: ch.Name, Network: ch.Network, Number: ch.Number}
			for _, p := range ch.Programs {
				row.Programmes = append(row.Programmes, teletext.Programme{Name: p.Title, Start: time.Unix(p.Start, 0), End: time.Unix(p.End, 0)})
			}
			result = append(result, row)
		}
		return result
	})
	return nil
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--healthcheck" {
		if err := serverHealthcheck(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	// Docker is the supported runtime. No desktop tray, browser launch,
	// firewall helper or unauthenticated playback listener.
	log.SetOutput(os.Stdout)
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	if os.Getenv("AUSSIETV_MODE") != "server" {
		log.Fatal("AussieTV requires the Docker server configuration; see docs/DOCKER.md")
	}
	webCfg, err := dockerWebConfigFromEnv(true)
	if err != nil {
		log.Fatal(err)
	}
	if webCfg != nil {
		base, err := os.UserCacheDir()
		if err != nil {
			log.Fatal(err)
		}
		if err := os.MkdirAll(base, 0700); err != nil {
			log.Fatal(err)
		}
		store, initial, err := openAccounts(filepath.Join(base, "aussietv-accounts.json"))
		if err != nil {
			log.Fatal(err)
		}
		webCfg.accounts = store
		if initial != "" {
			log.Printf("Initial AussieTV administrator: admin | temporary password: %s", initial)
		}
		if saved := store.data.Settings; saved != nil {
			values := map[string]string{"AUSSIETV_JELLYFIN_REGION": saved.FeedRegion, "AUSSIETV_JELLYFIN_STREAM_MODE": saved.FeedTransport,
				"AUSSIETV_EXTRA_AU_CHANNELS": "0", "AUSSIETV_TELETEXT_VIDEO": "0"}
			if saved.ExtraChannels {
				values["AUSSIETV_EXTRA_AU_CHANNELS"] = "1"
			}
			if saved.TeletextVideo {
				values["AUSSIETV_TELETEXT_VIDEO"] = "1"
			}
			for key, value := range values {
				if err := os.Setenv(key, value); err != nil {
					log.Fatal(err)
				}
			}
		}
	}
	feedCfg, feedEnabled, err := jellyfinConfigFromEnv()
	if err != nil {
		log.Fatal(err)
	}
	if webCfg == nil && !feedEnabled {
		log.Fatal("Configure at least one authenticated listener")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	initArtworkDiskCache()
	extraAustralianEnabled = os.Getenv("AUSSIETV_EXTRA_AU_CHANNELS") == "1"
	if providers, err := loadProviderSet(os.Getenv("AUSSIETV_PROVIDERS_FILE")); err != nil {
		log.Printf("Additional providers disabled: %v", err)
	} else {
		installedProviders = providers
		if len(providers.Channels) > 0 {
			log.Printf("Loaded %d additional channels", len(providers.Channels))
		}
	}
	if err := initTeletext(); err != nil {
		log.Printf("Teletext unavailable: %v", err)
	}
	supervisor := &feedSupervisor{}
	defer supervisor.Close()
	if feedEnabled {
		if err := supervisor.Replace(feedCfg, true); err != nil {
			log.Fatalf("Jellyfin listener: %v", err)
		}
		go warmProgrammeArtwork(ctx, feedCfg.Region)
		if syncCfg, err := artworkSyncFromEnv(feedCfg); err != nil {
			log.Printf("Jellyfin artwork sync disabled: %v", err)
			artworkSyncStatus.Lock()
			artworkSyncStatus.report.Status = err.Error()
			artworkSyncStatus.Unlock()
		} else if syncCfg != nil {
			go syncCfg.run(ctx)
		}
	}
	go runPublicBroadcasterChecks(ctx)
	go runSupplementalGuide(ctx, 30*time.Minute, refreshNHKGuide)
	go runSupplementalGuide(ctx, time.Minute, refreshNineGuide)
	log.Printf("AussieTV v%s server starting on %s/%s", version, runtime.GOOS, runtime.GOARCH)

	if webCfg == nil {
		log.Print("Jellyfin-only mode; browser listener disabled")
		<-ctx.Done()
		log.Print("AussieTV stopped")
		return
	}
	mux := http.NewServeMux()
	if teletextService != nil {
		mux.Handle("GET /teletext/", teletextService.Handler())
	}
	mux.HandleFunc("GET /", serveAppAsset)
	mux.HandleFunc("GET /api/artwork", artworkHandler)
	mux.HandleFunc("GET /api/logo", logoHandler)
	mux.HandleFunc("GET /api/channels", func(w http.ResponseWriter, r *http.Request) {
		jsonResponse(w, permittedGuide(loadChannels(r.URL.Query().Get("region")), requestViewer(r).Limit, time.Now()))
	})
	mux.HandleFunc("GET /hls", hlsHandler)
	listener, err := net.Listen("tcp", webCfg.bind)
	if err != nil {
		log.Fatalf("Browser listener: %v", err)
	}
	server = &http.Server{Handler: webCfg.handler(mux), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16}
	log.Printf("AussieTV browser listening at %s", listener.Addr())
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
	}()
	err = server.Serve(listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Printf("Browser server failed: %v", err)
		stop()
		<-done
		os.Exit(1)
	}
	stop()
	<-done
	log.Print("AussieTV stopped")
}
