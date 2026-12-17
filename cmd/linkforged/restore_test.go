package main

import (
	"os"
	"testing"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/click"
)

func TestRestoreCountersReadsTheStoredClicks(t *testing.T) {
	uri := os.Getenv("LF_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("LF_TEST_MONGO_URI is not set")
	}
	client, store, err := connectMongo(t.Context(), uri)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(t.Context()) }()
	if err := client.Database("linkforge").Collection("clicks").Drop(t.Context()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := store.Append(t.Context(), []click.Click{{Code: "old", At: now}, {Code: "old", At: now}}); err != nil {
		t.Fatal(err)
	}

	counters := click.NewCounters()
	defer counters.Close()
	if err := restoreCounters(t.Context(), store, counters); err != nil {
		t.Fatal(err)
	}
	top, err := counters.Top(t.Context(), click.Window{From: now.Add(-2 * time.Hour), To: now.Add(time.Hour)}, 1)
	if err != nil || len(top) != 1 || top[0] != (click.Total{Code: "old", Clicks: 2}) {
		t.Errorf("Top = %+v, %v; want 2 clicks on old", top, err)
	}
}
