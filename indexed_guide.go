package main

import (
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Prefer the regional XMLTV intervals when they cover the latest JSON listing.
// Keep the short JSON schedule when XMLTV is missing, conflicting or older.
func applyIndexedGuide(reader io.Reader, data *ChannelData) error {
	ids := make(map[string]bool, len(data.Channels))
	for _, ch := range data.Channels {
		ids[indexedGuideID(ch)] = true
	}
	listings := make(map[string][]Program, len(ids))
	limited := &io.LimitedReader{R: reader, N: 24 << 20}
	decoder := xml.NewDecoder(limited)

	inGuide, closed := false, false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		switch start := token.(type) {
		case xml.EndElement:
			closed = start.Name.Local == "tv"
		case xml.StartElement:
			if !inGuide {
				if start.Name.Local != "tv" {
					return errors.New("invalid regional XMLTV root")
				}
				inGuide = true
				continue
			}
			if closed {
				return errors.New("unexpected data after regional XMLTV")
			}
			if start.Name.Local != "programme" {
				if err := decoder.Skip(); err != nil {
					return err
				}
				continue
			}
			var item struct {
				Channel string        `xml:"channel,attr"`
				Start   string        `xml:"start,attr"`
				End     string        `xml:"stop,attr"`
				Ratings []xmlTVRating `xml:"rating"`
				Title   string        `xml:"title"`
			}
			if err := decoder.DecodeElement(&item, &start); err != nil {
				return err
			}
			if !ids[item.Channel] {
				continue
			}
			a, ea := parseProviderTime(item.Start)
			b, eb := parseProviderTime(item.End)
			title := strings.TrimSpace(item.Title)
			if ea != nil || eb != nil || !b.After(a) || b.Sub(a) > 48*time.Hour || !providerText(title, 300) {
				continue
			}
			listings[item.Channel] = append(listings[item.Channel], Program{
				Start: a.Unix(), End: b.Unix(), Title: title, Rating: australianRating(item.Ratings),
			})
		}
	}
	if !closed || limited.N <= 0 {
		return errors.New("regional XMLTV is incomplete or exceeds the size limit")
	}
	for id, rows := range listings {
		sort.Slice(rows, func(i, j int) bool { return rows[i].Start < rows[j].Start })
		for i := 1; i < len(rows); i++ {
			if rows[i-1].End > rows[i].Start {
				// A conflicting schedule cannot establish a reliable viewing limit.
				delete(listings, id)
				break
			}
		}
	}
	for i := range data.Channels {
		ch := &data.Channels[i]
		rows := listings[indexedGuideID(*ch)]
		if len(rows) == 0 {
			continue
		}
		if len(ch.Programs) == 0 || rows[len(rows)-1].End > ch.Programs[len(ch.Programs)-1].Start {
			ch.Programs = rows
		}
	}
	return nil
}

func indexedGuideID(ch Channel) string {
	if ch.guideID != "" {
		return ch.guideID
	}
	return ch.ID
}

func loadIndexedGuide(data *ChannelData) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceBase+data.Region+"/epg.xml.gz", nil)
	if err != nil {
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	reader, err := gzip.NewReader(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return
	}
	defer reader.Close()
	_ = applyIndexedGuide(reader, data)
}
