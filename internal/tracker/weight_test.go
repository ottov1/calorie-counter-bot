package tracker

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"calcnt/internal/food"
)

func near(got, want, tolerance float64) bool { return math.Abs(got-want) <= tolerance }

func TestLastWeightOfDayWins(t *testing.T) {
	f := setup(t)
	ctx := context.Background()

	if tr, err := f.tracker.Trend(ctx, alice, noon); tr != nil || err != nil {
		t.Fatalf("trend = %+v, err = %v, want none", tr, err)
	}

	out := f.say(alice, noon, food.Change{Action: food.ActionWeight, WeightKg: 79}, cheese(100))
	if out.WeightKg != 79 || len(out.Added) != 1 {
		t.Errorf("outcome = %+v", out)
	}
	if err := f.tracker.SetWeight(ctx, alice, 78.3, noon.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.say(bob, noon, food.Change{Action: food.ActionWeight, WeightKg: 100})

	tr, err := f.tracker.Trend(ctx, alice, noon)
	if err != nil {
		t.Fatal(err)
	}
	if tr.WeighIns != 1 || tr.Latest.Kg != 78.3 || !tr.LatestToday || tr.WeekKg != 78.3 || tr.WeekChange != nil || tr.Burn != nil {
		t.Errorf("trend = %+v", tr)
	}

	for _, bad := range []float64{0, 29, 301, math.NaN(), math.Inf(1)} {
		if err := f.tracker.SetWeight(ctx, alice, bad, noon); !errors.Is(err, ErrBadWeight) {
			t.Errorf("%v kg: err = %v, want ErrBadWeight", bad, err)
		}
	}
}

// Four weeks of 1800 kcal a day while losing 0.05 kg a day: burn = 1800 + 385.
func TestBurn(t *testing.T) {
	const eaten, lossPerDay, burn = 1800, 0.05, 2185
	first := noon.AddDate(0, 0, -(trendDays - 1))

	// fill logs the first n days, with a daily wobble of water weight.
	fill := func(f *fixture, n int, wobble float64) *Trend {
		at := first
		for i := range n {
			at = first.AddDate(0, 0, i)
			kg := 80 - lossPerDay*float64(i) + wobble*float64(i%2*2-1)
			f.say(alice, at, food.Change{Action: food.ActionWeight, WeightKg: kg}, cheese(eaten/4))
		}
		tr, err := f.tracker.Trend(context.Background(), alice, at)
		if err != nil {
			f.Fatal(err)
		}
		return tr
	}

	t.Run("exact", func(t *testing.T) {
		tr := fill(setup(t), trendDays, 0)
		if tr.Burn == nil || !near(tr.Burn.Kcal, burn, 1) || !near(tr.Burn.Intake, eaten, 0.1) || !near(tr.Burn.Margin, 0, 1) {
			t.Fatalf("burn = %+v", tr.Burn)
		}
		if tr.FoodDays != trendDays-1 {
			t.Errorf("food days = %d; the last weigh-in's day must not count", tr.FoodDays)
		}
		if tr.WeekChange == nil || !near(*tr.WeekChange, -7*lossPerDay, 0.001) {
			t.Errorf("week change = %v", tr.WeekChange)
		}
	})

	t.Run("noise stays within the margin", func(t *testing.T) {
		tr := fill(setup(t), trendDays, 0.6)
		if tr.Burn == nil || tr.Burn.Margin < 50 || !near(tr.Burn.Kcal, burn, tr.Burn.Margin) {
			t.Errorf("burn = %+v", tr.Burn)
		}
	})

	t.Run("two weeks needed", func(t *testing.T) {
		if tr := fill(setup(t), MinBurnDays, 0); tr.Burn != nil {
			t.Errorf("burn after %d days: %+v", tr.Days, tr.Burn)
		}
		if tr := fill(setup(t), MinBurnDays+1, 0); tr.Burn == nil {
			t.Errorf("no burn after %d days", tr.Days)
		}
	})
}
