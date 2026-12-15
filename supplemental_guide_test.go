package main

import (
	"strings"
	"testing"
	"time"
)

func TestSupplementalNHKGuide(t *testing.T) {
	day := time.Date(2026, 12, 15, 0, 0, 0, 0, time.FixedZone("JST", 9*3600))
	fixture := `{"data":[
		{"title":"NHK NEWSLINE","startTime":"2026-12-15T00:00:00+09:00","endTime":"2026-12-15T00:28:00+09:00","wstrm":1},
		{"title":"INFO","episodeTitle":"Promo","startTime":"2026-12-15T00:28:00+09:00","endTime":"2026-12-15T00:30:00+09:00","wstrm":1},
		{"title":"Journeys in Japan","episodeTitle":"Winter","startTime":"2026-12-15T00:30:00+09:00","endTime":"2026-12-15T00:55:00+09:00","wstrm":1},
		{"title":"Japan-only","startTime":"2026-12-15T00:30:00+09:00","endTime":"2026-12-15T01:00:00+09:00","wstrm":0}
	]}`
	programmes, err := parseNHKGuide(strings.NewReader(fixture), day)
	if err != nil || len(programmes) != 2 {
		t.Fatalf("invalid NHK guide: %+v %v", programmes, err)
	}
	if programmes[0].Start != day.Unix() || programmes[0].End != day.Add(28*time.Minute).Unix() ||
		programmes[1].Title != "Journeys in Japan · Winter" || programmes[1].Rating != "" {
		t.Fatalf("NHK guide lost dates, intervals or titles: %+v", programmes)
	}
	if _, allowed := viewingDeadline(Channel{Programs: programmes}, "PG", day.Add(time.Minute)); allowed {
		t.Fatal("unrated NHK programme was allowed by parental controls")
	}
}

func TestSupplementalNineGuide(t *testing.T) {
	channel := nineGuideChannels[0]
	now := time.Date(2026, 12, 15, 4, 50, 0, 0, time.UTC)
	fixture := `{"data":{"getLXP":{
		"switcherRail":[{"id":381,"slug":"9crime","selected":true,"programStartDate":"2026-12-15T04:39:09Z","programEndDate":"2026-12-15T05:26:22Z"}],
		"stream":{"display":{"listings":[{
			"title":"Murder In The Heartland","subtitle":"First episode","classification":"M",
			"startDate":"2024-02-25T13:00:00Z","endDate":"2030-12-30T13:00:00Z",
			"programStartDate":"2026-12-15T04:39:09Z","programEndDate":"2026-12-15T05:26:22Z",
			"secondaryListing":{"title":"Murder In The Heartland","subTitle":"Second episode",
				"programStartDate":"2026-12-15T05:26:23Z","programEndDate":"2026-12-15T06:13:34Z"}
		}]}}
	}}}`
	programmes, err := parseNineGuide(strings.NewReader(fixture), channel, now)
	if err != nil || len(programmes) != 2 {
		t.Fatalf("invalid 9Now listings: %+v %v", programmes, err)
	}
	if programmes[0].Title != "Murder In The Heartland · First episode" || programmes[0].Rating != "M" ||
		programmes[1].Title != "Murder In The Heartland · Second episode" || programmes[1].Rating != "" {
		t.Fatalf("9Now episode or classification was lost: %+v", programmes)
	}
	if _, err := parseNineGuide(strings.NewReader(fixture), nineGuideChannels[1], now); err == nil {
		t.Fatal("accepted a response for the wrong 9Now channel")
	}
	if _, err := parseNineGuide(strings.NewReader(fixture), channel, now.Add(time.Hour)); err == nil {
		t.Fatal("accepted a stale On Air Now response")
	}
	if _, allowed := viewingDeadline(Channel{Programs: programmes}, "PG", now); allowed {
		t.Fatal("M-rated 9Now programme was allowed for a PG account")
	}
	if _, allowed := viewingDeadline(Channel{Programs: programmes}, "M", now.Add(time.Hour)); allowed {
		t.Fatal("the unrated next programme borrowed the previous classification")
	}
}
