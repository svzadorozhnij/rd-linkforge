package mongodb

import (
	"context"
	"testing"

	"github.com/skskuzan/rd-linkforge/internal/click"
)

func TestClickStoreHourTotals(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()

	if none, err := s.HourTotals(ctx); err != nil || len(none) != 0 {
		t.Errorf("an empty collection = %v, %v", none, err)
	}
	if err := s.Append(ctx, []click.Click{
		{Code: "a", At: at(1)}, {Code: "a", At: at(59)}, {Code: "a", At: at(60)}, {Code: "b", At: at(2)},
	}); err != nil {
		t.Fatal(err)
	}
	totals, err := s.HourTotals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]int64)
	for _, total := range totals {
		got[total.Code+total.Hour.Format(" 15:04:05")] = total.Clicks
	}
	want := map[string]int64{"a 10:00:00": 2, "a 11:00:00": 1, "b 10:00:00": 1}
	if len(got) != len(want) {
		t.Fatalf("HourTotals = %v, want %v", got, want)
	}
	for key, clicks := range want {
		if got[key] != clicks {
			t.Errorf("%s = %d, want %d", key, got[key], clicks)
		}
	}
}
