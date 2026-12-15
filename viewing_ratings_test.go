package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestViewingRatingsAndPlayback(t *testing.T) {
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ch := Channel{ID: "test", Stream: "https://example.com/live.m3u8", Official: "https://example.com", BrowserPlayer: "nasa-iss", Programs: []Program{
		{Start: start.Unix(), End: start.Add(time.Hour).Unix(), Title: "Family show"},
		{Start: start.Add(time.Hour).Unix(), End: start.Add(2 * time.Hour).Unix(), Title: "Later show"},
	}}
	data := ChannelData{Region: "Melbourne", Channels: []Channel{ch}}
	xml := `<tv><programme channel="test" start="20261215120000 +0000" stop="20261215130000 +0000"><title>Family show</title><rating><value>PG</value></rating></programme>
	<programme channel="test" start="20261215130000 +0000" stop="20261215140000 +0000"><title>Later show</title><rating><value>MA 15+</value></rating></programme></tv>`
	if err := applyIndexedGuide(strings.NewReader(xml), &data); err != nil {
		t.Fatal(err)
	}
	now := start.Add(30 * time.Minute)
	allowed := permittedGuide(data, "PG", now)
	if len(allowed.Channels) != 1 || allowed.Channels[0].Playback == "" || allowed.Channels[0].Stream != "" || allowed.Channels[0].Official != "" || allowed.Channels[0].BrowserPlayer != "" || len(allowed.Channels[0].Programs) != 1 {
		t.Fatalf("restricted guide leaked a target or blocked eligible playback: %+v", allowed)
	}
	if len(permittedGuide(data, "PG", now.Add(time.Hour)).Channels) != 0 || len(permittedGuide(data, "MA15+", now.Add(2*time.Hour)).Channels) != 0 {
		t.Fatal("over-limit or unrated listings were allowed")
	}
	deadline, ok := viewingDeadline(data.Channels[0], "PG", now)
	if !ok || !deadline.Equal(start.Add(time.Hour)) {
		t.Fatal("incorrect playback cutoff")
	}
	var request = httptest.NewRequest("GET", "/hls?ch=test&region=Melbourne&u=https://example.com/live.m3u8", nil)
	request = request.WithContext(context.WithValue(request.Context(), viewerContextKey{}, viewerAccount{Limit: "PG"}))
	w := httptest.NewRecorder()
	hlsHandler(w, request)
	if w.Code != 403 {
		t.Fatalf("raw restricted stream accepted: %d", w.Code)
	}
	protected := protectedPlaylistURL("test", "Melbourne", ch.Stream)
	r := httptest.NewRequest("GET", protected, nil)
	token := r.URL.Query().Get("media")
	if strings.Contains(protected, "example.com") || openMediaToken("test", "Melbourne", token) != ch.Stream || openMediaToken("wrong", "Melbourne", token) != "" || openMediaToken("test", "Sydney", token) != "" {
		t.Fatal("media token does not hide and bind the stream URL")
	}
}
