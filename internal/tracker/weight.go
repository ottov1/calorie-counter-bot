package tracker

import (
	"context"
	"math"
	"time"

	"calcnt/internal/food"
)

const (
	trendDays = 28 // looks back four weeks
	weekDays  = 7

	kcalPerKg = 7700 // energy in 1 kg of body weight, a common rule of thumb

	// Below this, water and salt hide the real change.
	minWeekWeighIns = 3
	MinBurnWeighIns = 8
	MinBurnDays     = 14 // from the first to the last weigh-in
	MinBurnFoodDays = 10
)

// Trend compares body weight with food over the last four weeks.
type Trend struct {
	Latest      food.Weight
	LatestToday bool
	WeekKg      float64  // average of the last 7 days, 0 if there is none
	WeekChange  *float64 // kg against the 7 days before, nil if there is too little data

	WeighIns int
	Days     int // from the first to the last weigh-in
	FoodDays int // days with food in that time
	Burn     *Burn
}

// Burn is an estimate of the energy used per day.
type Burn struct {
	Intake float64 // average kcal eaten per day
	Kcal   float64
	Margin float64 // the real value is probably within Kcal ± Margin
}

// SetWeight saves today's body weight. The last one of a day wins.
func (t *Tracker) SetWeight(ctx context.Context, userID int64, kg float64, at time.Time) error {
	if !validWeight(kg) {
		return ErrBadWeight
	}

	tb, err := t.open(ctx, userID, at)
	if err != nil {
		return err
	}

	return t.store.SetWeight(ctx, userID, food.Weight{Day: tb.day, Kg: kg})
}

// Trend returns nil if there was no weigh-in in the last four weeks.
func (t *Tracker) Trend(ctx context.Context, userID int64, at time.Time) (*Trend, error) {
	tb, err := t.open(ctx, userID, at)
	if err != nil {
		return nil, err
	}

	today, err := time.Parse(dayFormat, tb.day)
	if err != nil {
		return nil, err
	}
	since := today.AddDate(0, 0, 1-trendDays).Format(dayFormat)

	weights, err := t.store.Weights(ctx, userID, since)
	if err != nil || len(weights) == 0 {
		return nil, err
	}
	kcal, err := t.store.KcalByDay(ctx, userID, since)
	if err != nil {
		return nil, err
	}

	return trendOf(today, weights, kcal)
}

// trendOf does the math. Weights are sorted by day and not empty.
func trendOf(today time.Time, weights []food.Weight, kcal map[string]float64) (*Trend, error) {
	ages := make([]float64, len(weights)) // days before today
	var week, before average

	for i, w := range weights {
		day, err := time.Parse(dayFormat, w.Day)
		if err != nil {
			return nil, err
		}
		ages[i] = math.Round(today.Sub(day).Hours() / 24)

		switch {
		case ages[i] < weekDays:
			week.add(w.Kg)
		case ages[i] < 2*weekDays:
			before.add(w.Kg)
		}
	}

	last := len(weights) - 1
	tr := &Trend{
		Latest:      weights[last],
		LatestToday: ages[last] == 0,
		WeekKg:      week.value(),
		WeighIns:    len(weights),
		Days:        int(ages[0] - ages[last]),
	}
	if week.n >= minWeekWeighIns && before.n >= minWeekWeighIns {
		change := week.value() - before.value()
		tr.WeekChange = &change
	}

	// The last weigh-in shows what was eaten before that day, not on it.
	var intake average
	for day, eaten := range kcal {
		if day >= weights[0].Day && day < weights[last].Day {
			intake.add(eaten)
		}
	}
	tr.FoodDays = intake.n

	if tr.WeighIns < MinBurnWeighIns || tr.Days < MinBurnDays || tr.FoodDays < MinBurnFoodDays {
		return tr, nil
	}

	perDay, margin := slope(ages, weights)
	tr.Burn = &Burn{
		Intake: intake.value(),
		Kcal:   intake.value() - perDay*kcalPerKg,
		Margin: margin * kcalPerKg,
	}

	return tr, nil
}

// slope fits a straight line through the weights, so one odd day matters little.
// It returns kg per day and the uncertainty: two standard errors.
func slope(ages []float64, weights []food.Weight) (perDay, margin float64) {
	var x, y average
	for i, w := range weights {
		x.add(-ages[i])
		y.add(w.Kg)
	}

	var xx, xy float64
	for i, w := range weights {
		dx := -ages[i] - x.value()
		xx += dx * dx
		xy += dx * (w.Kg - y.value())
	}
	perDay = xy / xx

	var missed float64 // squared distance to the line
	for i, w := range weights {
		d := w.Kg - y.value() - perDay*(-ages[i]-x.value())
		missed += d * d
	}

	return perDay, 2 * math.Sqrt(missed/float64(len(weights)-2)/xx)
}

type average struct {
	sum float64
	n   int
}

func (a *average) add(v float64) { a.sum += v; a.n++ }

func (a *average) value() float64 {
	if a.n == 0 {
		return 0
	}

	return a.sum / float64(a.n)
}
