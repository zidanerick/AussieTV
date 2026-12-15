package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	nhkGuideID   = "public-nhk-world"
	nhkGuideBase = "https://masterpl.hls.nhkworld.jp/epg/w/"
	nineGuideURL = "https://api.9now.com.au/web/metadata/live-experience"
)

type nineGuideChannel struct {
	indexID string
	slug    string
	id      int
}

var nineGuideChannels = []nineGuideChannel{
	{"mjh-9crime-fast", "9crime", 381},
	{"mjh-9mysteryparanormal-fast", "9mysteryparanormal", 627},
	{"mjh-taronga-247-fast", "taronga-247", 734},
}

// Fixed, public programme metadata hosts. Do not send browser account or
// playback credentials, follow redirects, or use playback URLs from the data.
var supplementalGuideClient = &http.Client{
	Transport:     mediaClient.Transport,
	Timeout:       8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var supplementalSchedules = struct {
	sync.RWMutex
	programmes map[string][]Program
}{programmes: make(map[string][]Program)}

func fetchGuideJSON(ctx context.Context, address string, decode func(io.Reader) ([]Program, error)) ([]Program, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := supplementalGuideClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("supplemental schedule is unavailable")
	}
	limit := &io.LimitedReader{R: res.Body, N: 2 << 20}
	programmes, err := decode(limit)
	if limit.N <= 0 {
		return nil, errors.New("supplemental schedule exceeds the size limit")
	}
	return programmes, err
}

func guideProgram(title, subtitle string, start, end time.Time, rating string) (Program, bool) {
	title = strings.TrimSpace(title)
	if title == "" || len(title) > 300 || strings.ContainsFunc(title, unicode.IsControl) || start.IsZero() || !end.After(start) || end.Sub(start) > 24*time.Hour {
		return Program{}, false
	}
	subtitle = strings.TrimSpace(subtitle)
	if subtitle != "" && !strings.EqualFold(title, subtitle) && len(title+" · "+subtitle) <= 300 && !strings.ContainsFunc(subtitle, unicode.IsControl) {
		title += " · " + subtitle
	}
	return Program{Start: start.Unix(), End: end.Unix(), Title: title, Rating: rating}, true
}

func parseNHKGuide(reader io.Reader, day time.Time) ([]Program, error) {
	var response struct {
		Data []struct {
			Title        string
			EpisodeTitle string
			StartTime    time.Time
			EndTime      time.Time
			WorldStream  int `json:"wstrm"`
		}
	}
	if err := json.NewDecoder(reader).Decode(&response); err != nil {
		return nil, err
	}
	var programmes []Program
	for _, item := range response.Data {
		// INFO entries are station promos. Preserve the actual broadcast
		// interval between the named programmes on either side.
		if item.WorldStream != 1 || strings.EqualFold(strings.TrimSpace(item.Title), "INFO") ||
			item.StartTime.Before(day) || !item.StartTime.Before(day.Add(24*time.Hour)) {
			continue
		}
		if programme, ok := guideProgram(item.Title, item.EpisodeTitle, item.StartTime, item.EndTime, ""); ok {
			programmes = append(programmes, programme)
		}
	}
	sort.Slice(programmes, func(i, j int) bool { return programmes[i].Start < programmes[j].Start })
	for i := 1; i < len(programmes); i++ {
		if programmes[i].Start < programmes[i-1].End {
			return nil, errors.New("overlapping NHK listings")
		}
	}
	return programmes, nil
}

type nineGuideListing struct {
	Title          string
	Subtitle       string
	Classification string
	Start          time.Time         `json:"programStartDate"`
	End            time.Time         `json:"programEndDate"`
	Next           *nineGuideListing `json:"secondaryListing"`
}

func (item nineGuideListing) programme() (Program, bool) {
	rating := australianRating([]xmlTVRating{{Value: item.Classification}})
	return guideProgram(item.Title, item.Subtitle, item.Start, item.End, rating)
}

func parseNineGuide(reader io.Reader, channel nineGuideChannel, now time.Time) ([]Program, error) {
	var response struct {
		Errors []json.RawMessage
		Data   struct {
			Experience struct {
				Switcher []struct {
					Slug     string
					ID       int
					Selected bool
					Start    time.Time `json:"programStartDate"`
					End      time.Time `json:"programEndDate"`
				} `json:"switcherRail"`
				Stream struct {
					Display struct {
						Listings []nineGuideListing
					}
				}
			} `json:"getLXP"`
		}
	}
	if err := json.NewDecoder(reader).Decode(&response); err != nil {
		return nil, err
	}
	experience := response.Data.Experience
	if len(response.Errors) > 0 || len(experience.Stream.Display.Listings) == 0 {
		return nil, errors.New("9Now listings unavailable")
	}
	for _, item := range experience.Stream.Display.Listings {
		current, ok := item.programme()
		if !ok || now.Unix() < current.Start || now.Unix() >= current.End {
			continue
		}
		for _, entry := range experience.Switcher {
			if !entry.Selected || entry.Slug != channel.slug || entry.ID != channel.id ||
				!entry.Start.Equal(item.Start) || !entry.End.Equal(item.End) {
				continue
			}
			programmes := []Program{current}
			if item.Next != nil {
				if next, valid := item.Next.programme(); valid && next.Start >= current.End {
					programmes = append(programmes, next)
				}
			}
			return programmes, nil
		}
	}
	return nil, errors.New("no matching current 9Now programme")
}

func refreshNHKGuide(ctx context.Context) {
	japan := time.FixedZone("JST", 9*60*60)
	now := time.Now().In(japan)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, japan)
	var programmes []Program
	for _, day := range []time.Time{today, today.AddDate(0, 0, 1)} {
		rows, err := fetchGuideJSON(ctx, nhkGuideBase+day.Format("20060102")+".json", func(reader io.Reader) ([]Program, error) {
			return parseNHKGuide(reader, day)
		})
		if err == nil {
			programmes = append(programmes, rows...)
		}
	}
	updateSupplementalGuide(nhkGuideID, programmes)
}

func refreshNineGuide(ctx context.Context) {
	for _, channel := range nineGuideChannels {
		address := nineGuideURL + "?" + url.Values{"slug": {channel.slug}}.Encode()
		rows, err := fetchGuideJSON(ctx, address, func(reader io.Reader) ([]Program, error) {
			return parseNineGuide(reader, channel, time.Now())
		})
		if err == nil {
			updateSupplementalGuide(channel.indexID, rows)
		}
	}
}

func updateSupplementalGuide(id string, programmes []Program) {
	if len(programmes) == 0 {
		return
	}
	supplementalSchedules.Lock()
	supplementalSchedules.programmes[id] = programmes
	supplementalSchedules.Unlock()
}

func runSupplementalGuide(ctx context.Context, interval time.Duration, refresh func(context.Context)) {
	if !extraAustralianEnabled {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func channelWithSupplementalGuide(ch Channel) Channel {
	// Prefer the existing schedule for channels that regain regional listings.
	if len(ch.Programs) > 0 {
		return ch
	}
	supplementalSchedules.RLock()
	if programmes := supplementalSchedules.programmes[ch.ID]; len(programmes) > 0 {
		ch.Programs = programmes
	}
	supplementalSchedules.RUnlock()
	return ch
}
