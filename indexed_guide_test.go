package main

import (
	"strings"
	"testing"
	"time"
)

func TestIndexedGuideAddsSchedulesAndKeepsBroadcastGaps(t *testing.T) {
	at := time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)
	data := makeData(map[string]Entry{
		"stream-id": {Name: "ABC Family", Network: "ABC", GuideID: "guide-id"},
		"unlisted":  {Name: "ABC NEWS", Network: "ABC"},
	}, "Melbourne")
	fixture := `<?xml version="1.0"?>
<tv>
  <channel id="guide-id"><display-name>ABC Family</display-name></channel>
  <programme channel="guide-id" start="20261215150000 +0000" stop="20261215151500 +0000"><title>Second show</title><rating><value>PG</value></rating></programme>
  <programme channel="guide-id" start="20261215120000 +0000" stop="20261215123000 +0000"><title>First show</title><rating><value>G</value></rating></programme>
</tv>`
	if err := applyIndexedGuide(strings.NewReader(fixture), &data); err != nil {
		t.Fatal(err)
	}
	var updated, unlisted Channel
	for _, ch := range data.Channels {
		if ch.ID == "stream-id" {
			updated = ch
		} else {
			unlisted = ch
		}
	}
	if len(updated.Programs) != 2 || updated.Programs[0].Start != at.Unix() ||
		updated.Programs[0].End != at.Add(30*time.Minute).Unix() || updated.Programs[1].Rating != "PG" {
		t.Fatalf("wrong schedule: %+v", updated.Programs)
	}
	if _, ok := viewingDeadline(updated, "PG", at.Add(time.Hour)); ok {
		t.Fatal("guide gap allowed rated playback")
	}
	if len(unlisted.Programs) != 0 {
		t.Fatal("a schedule was invented for an unlisted channel")
	}
}

func TestIndexedGuideKeepsNewerJSONAndRejectsPartialXML(t *testing.T) {
	row := `<programme channel="test" start="20261215120000 +0000" stop="20261215123000 +0000"><title>Old XML</title><rating><value>G</value></rating></programme>`
	newer := Program{Start: time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC).Unix(), Title: "Newer JSON"}
	data := ChannelData{Channels: []Channel{{ID: "test", Programs: []Program{newer}}}}
	if err := applyIndexedGuide(strings.NewReader("<tv>"+row+"</tv>"), &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Channels[0].Programs) != 1 || data.Channels[0].Programs[0] != newer {
		t.Fatal("older XML displaced the newer guide")
	}
	data.Channels[0].Programs = nil
	if err := applyIndexedGuide(strings.NewReader("<tv>"+row), &data); err == nil || len(data.Channels[0].Programs) != 0 {
		t.Fatal("partial XML was applied")
	}
	if err := applyIndexedGuide(strings.NewReader("<tv>"+row+row+"</tv>"), &data); err != nil || len(data.Channels[0].Programs) != 0 {
		t.Fatal("conflicting XML was applied")
	}
}
