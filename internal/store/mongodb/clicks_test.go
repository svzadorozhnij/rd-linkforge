package mongodb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/skskuzan/rd-linkforge/internal/click"
)

// testStore connects to LF_TEST_MONGO_URI, empties the clicks collection of the database
// linkforge_test and creates the indexes.
// The tests are skipped when the variable is not set.
func testStore(t *testing.T) (*ClickStore, *mongo.Database) {
	t.Helper()

	uri := os.Getenv("LF_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("LF_TEST_MONGO_URI is not set: run `docker compose up -d --wait mongo` and see the README")
	}

	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })

	ctx := context.Background()
	db := client.Database("linkforge_test")
	if err := db.Collection("clicks").Drop(ctx); err != nil {
		t.Fatalf("drop: %v", err)
	}

	s := NewClickStore(db)
	if err := s.EnsureIndexes(ctx); err != nil {
		t.Fatalf("EnsureIndexes: %v", err)
	}

	return s, db
}

func at(minute int) time.Time {
	return time.Date(2030, 1, 2, 10, minute, 0, 123000000, time.UTC)
}

func TestClickStoreAppendAndRange(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()

	batch := []click.Click{
		{Code: "a", At: at(30), IPHash: "h3", Referer: "https://r", UserAgent: "ua", Country: "UA"},
		{Code: "a", At: at(10), IPHash: "h1"},
		{Code: "b", At: at(20), IPHash: "hb"},
		{Code: "a", At: at(20), IPHash: "h2"},
		{Code: "a", At: at(40), IPHash: "h4"},
	}
	if err := s.Append(ctx, batch); err != nil {
		t.Fatalf("Append: %v", err)
	}

	got, err := s.Range(ctx, "a", click.Window{From: at(10), To: at(40)})
	if err != nil {
		t.Fatalf("Range: %v", err)
	}
	if len(got) != 3 || got[0].IPHash != "h1" || got[1].IPHash != "h2" || got[2].IPHash != "h3" {
		t.Fatalf("Range = %+v, want h1 h2 h3: oldest first, From included, To excluded, only code a", got)
	}
	if !got[2].At.Equal(at(30)) || got[2].Referer != "https://r" || got[2].UserAgent != "ua" || got[2].Country != "UA" || got[2].Code != "a" {
		t.Errorf("fields were not kept: %+v", got[2])
	}

	if none, err := s.Range(ctx, "unknown", click.Window{From: at(0), To: at(59)}); err != nil || len(none) != 0 {
		t.Errorf("unknown code = %v, %v", none, err)
	}
	if none, err := s.Range(ctx, "a", click.Window{From: at(50), To: at(59)}); err != nil || len(none) != 0 {
		t.Errorf("empty window = %v, %v", none, err)
	}
}

func TestClickStoreAppendSeveralBatches(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()

	if err := s.Append(ctx, nil); err != nil {
		t.Errorf("Append(nil) = %v, want nil", err)
	}
	for batch := 0; batch < 3; batch++ {
		clicks := make([]click.Click, 500)
		for i := range clicks {
			clicks[i] = click.Click{Code: "big", At: at(0).Add(time.Duration(batch*500+i) * time.Millisecond), IPHash: fmt.Sprint(batch, "-", i)}
		}
		if err := s.Append(ctx, clicks); err != nil {
			t.Fatalf("Append batch %d: %v", batch, err)
		}
	}

	got, err := s.Range(ctx, "big", click.Window{From: at(0), To: at(0).Add(time.Hour)})
	if err != nil || len(got) != 1500 {
		t.Errorf("Range = %d clicks, %v; want 1500", len(got), err)
	}
}

func TestClickStoreCanceledContext(t *testing.T) {
	s, _ := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := s.Append(ctx, []click.Click{{Code: "a", At: at(1)}}); !errors.Is(err, context.Canceled) {
		t.Errorf("Append err = %v, want context.Canceled", err)
	}
	if _, err := s.Range(ctx, "a", click.Window{From: at(0), To: at(59)}); !errors.Is(err, context.Canceled) {
		t.Errorf("Range err = %v, want context.Canceled", err)
	}
}

func TestClickStoreIndexes(t *testing.T) {
	s, db := testStore(t)
	ctx := context.Background()

	if err := s.EnsureIndexes(ctx); err != nil {
		t.Fatalf("second EnsureIndexes: %v", err)
	}

	cur, err := db.Collection("clicks").Indexes().List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var indexes []struct {
		Key                bson.D `bson:"key"`
		ExpireAfterSeconds *int64 `bson:"expireAfterSeconds"`
	}
	if err := cur.All(ctx, &indexes); err != nil {
		t.Fatal(err)
	}

	var compound, ttl bool
	for _, ix := range indexes {
		var fields []string
		for _, e := range ix.Key {
			fields = append(fields, e.Key)
		}
		switch fmt.Sprint(fields) {
		case "[code ts]":
			compound = true
		case "[ts]":
			ttl = ix.ExpireAfterSeconds != nil && *ix.ExpireAfterSeconds == 90*24*3600
		}
	}
	if !compound {
		t.Error("no index on (code, ts)")
	}
	if !ttl {
		t.Error("no TTL index on ts that expires after 90 days (7776000 seconds)")
	}
}
