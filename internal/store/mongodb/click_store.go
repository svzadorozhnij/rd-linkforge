// Package mongodb stores click events in MongoDB.
package mongodb

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/skskuzan/rd-linkforge/internal/click"
)

// clickTTL is how long MongoDB keeps a click before its TTL index removes it.
const clickTTL = 90 * 24 * time.Hour

// ClickStore keeps click events in the collection "clicks". It is safe for concurrent use,
// because the driver's collection is.
type ClickStore struct {
	clicks *mongo.Collection
}

var _ click.Store = (*ClickStore)(nil)

// clickDoc is the stored form of a click, so the collection's field names do not depend on
// the domain type.
type clickDoc struct {
	Code      string    `bson:"code"`
	At        time.Time `bson:"ts"`
	IPHash    string    `bson:"ip_hash"`
	UserAgent string    `bson:"user_agent"`
	Referer   string    `bson:"referer"`
	Country   string    `bson:"country"`
}

// NewClickStore uses the collection "clicks" of db.
func NewClickStore(db *mongo.Database) *ClickStore {
	return &ClickStore{clicks: db.Collection("clicks")}
}

// EnsureIndexes creates the indexes that are missing. It can run again.
func (s *ClickStore) EnsureIndexes(ctx context.Context) error {
	_, err := s.clicks.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "code", Value: 1}, {Key: "ts", Value: 1}}},
		{
			Keys:    bson.D{{Key: "ts", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(int32(clickTTL / time.Second)),
		},
	})
	if err != nil {
		return fmt.Errorf("ensure click indexes: %w", err)
	}
	return nil
}

// Append inserts the whole batch at once. An empty batch sends nothing.
func (s *ClickStore) Append(ctx context.Context, batch []click.Click) error {
	if len(batch) == 0 {
		return nil
	}

	docs := make([]clickDoc, len(batch))
	for i, c := range batch {
		docs[i] = clickDoc{
			Code:      c.Code,
			At:        c.At.UTC(),
			IPHash:    c.IPHash,
			UserAgent: c.UserAgent,
			Referer:   c.Referer,
			Country:   c.Country,
		}
	}

	if _, err := s.clicks.InsertMany(ctx, docs); err != nil {
		return fmt.Errorf("append %d clicks: %w", len(batch), err)
	}
	return nil
}

// Range returns the clicks of code with a time in [w.From, w.To), oldest first.
func (s *ClickStore) Range(ctx context.Context, code string, w click.Window) ([]click.Click, error) {
	filter := bson.D{
		{Key: "code", Value: code},
		{Key: "ts", Value: bson.D{{Key: "$gte", Value: w.From}, {Key: "$lt", Value: w.To}}},
	}
	cur, err := s.clicks.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "ts", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("find clicks of %q: %w", code, err)
	}

	var docs []clickDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("read clicks of %q: %w", code, err)
	}

	clicks := make([]click.Click, len(docs))
	for i, d := range docs {
		clicks[i] = click.Click{
			Code:      d.Code,
			At:        d.At.UTC(),
			IPHash:    d.IPHash,
			Referer:   d.Referer,
			UserAgent: d.UserAgent,
			Country:   d.Country,
		}
	}
	return clicks, nil
}

// HourTotals counts all stored clicks by link and UTC hour, in no particular order.
func (s *ClickStore) HourTotals(ctx context.Context) ([]click.HourTotal, error) {
	cur, err := s.clicks.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{
				{Key: "code", Value: "$code"},
				{Key: "hour", Value: bson.D{{Key: "$dateTrunc", Value: bson.D{
					{Key: "date", Value: "$ts"},
					{Key: "unit", Value: "hour"},
				}}}},
			}},
			{Key: "clicks", Value: bson.D{{Key: "$sum", Value: int64(1)}}},
		}}},
	})
	if err != nil {
		return nil, fmt.Errorf("count clicks: %w", err)
	}

	var docs []struct {
		ID struct {
			Code string    `bson:"code"`
			Hour time.Time `bson:"hour"`
		} `bson:"_id"`
		Clicks int64 `bson:"clicks"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("read click counts: %w", err)
	}

	totals := make([]click.HourTotal, len(docs))
	for i, d := range docs {
		totals[i] = click.HourTotal{Code: d.ID.Code, Hour: d.ID.Hour.UTC(), Clicks: d.Clicks}
	}
	return totals, nil
}
