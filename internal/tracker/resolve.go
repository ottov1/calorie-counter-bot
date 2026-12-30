package tracker

import (
	"errors"
	"fmt"
	"slices"

	"calcnt/internal/food"
)

// Sanity limits. Anything outside is a parsing mistake, not a meal.
const (
	maxGrams          = 10_000
	maxPortion        = 50
	maxKcalPer100g    = 900 // pure fat
	maxProteinPer100g = 100
	maxKcalTarget     = 20_000
	maxProteinTarget  = 1_000
)

var errBadChange = errors.New("invalid change")

// resolved is the effect of a list of changes, before saving.
type resolved struct {
	added   []food.Entry
	edited  []food.Entry
	deleted []food.Entry
	open    []food.Change // need an answer first
	targets food.Targets
}

// resolve checks the model's changes against today's entries.
func resolve(today []food.Entry, targets food.Targets, changes []food.Change) (resolved, error) {
	r := resolved{targets: targets}

	for _, c := range changes {
		if q := question(today, c); q != "" {
			c.Question = q
			r.open = append(r.open, c)
			continue
		}

		if err := r.add(today, c); err != nil {
			return resolved{}, fmt.Errorf("%s %q: %w", c.Action, c.Name, err)
		}
	}

	return r, nil
}

// fillSaved copies nutrition from saved foods. The model only says which food
// it is, so it can't get the numbers wrong.
func fillSaved(saved []food.Saved, changes []food.Change) ([]food.Change, error) {
	filled := slices.Clone(changes)

	for i := range filled {
		c := &filled[i]
		if c.FoodID == 0 {
			continue
		}

		at := slices.IndexFunc(saved, func(f food.Saved) bool { return f.ID == c.FoodID })
		if at < 0 {
			return nil, fmt.Errorf("saved food %d: %w", c.FoodID, errBadChange)
		}

		f := saved[at]
		c.Name, c.KcalPer100g, c.ProteinPer100g, c.Source = f.Name, f.KcalPer100g, f.ProteinPer100g, food.SourceSaved
	}

	return filled, nil
}

// question returns what to ask before the change can be applied, or "".
func question(today []food.Entry, c food.Change) string {
	if c.Question != "" {
		return c.Question
	}
	if c.Action != food.ActionAdd {
		return ""
	}
	if !hasAmount(c) {
		return fmt.Sprintf("How much %s did you have?", c.Name)
	}

	// Same food again: a second helping or a correction? Only the user knows.
	if i := indexOf(today, c.EntryID); i >= 0 {
		return fmt.Sprintf("You already have %s (%.0fg) today. Add another or replace it?", today[i].Name, today[i].Grams())
	}

	return ""
}

// needsText reports whether buttons are not enough to answer the question.
func needsText(c food.Change) bool {
	return c.Action != food.ActionAdd || c.EntryID == 0 || !hasAmount(c)
}

func hasAmount(c food.Change) bool { return c.EatenGrams > 0 || c.WholeGrams > 0 }

func (r *resolved) add(today []food.Entry, c food.Change) error {
	switch c.Action {
	case food.ActionAdd:
		e := food.Entry{Portion: 1, Source: food.SourceEstimate}
		update(&e, c)
		r.added = append(r.added, e)
		return validate(e)

	case food.ActionEdit:
		// Two edits of one entry build on each other.
		if i := indexOf(r.edited, c.EntryID); i >= 0 {
			update(&r.edited[i], c)
			return validate(r.edited[i])
		}

		i := indexOf(today, c.EntryID)
		if i < 0 {
			return errBadChange
		}
		e := today[i]
		update(&e, c)
		r.edited = append(r.edited, e)
		return validate(e)

	case food.ActionDelete:
		i := indexOf(today, c.EntryID)
		if i < 0 {
			return errBadChange
		}
		r.deleted = append(r.deleted, today[i])
		return nil

	case food.ActionTarget:
		if c.KcalTarget > 0 {
			r.targets.Kcal = c.KcalTarget
		}
		if c.ProteinTarget > 0 {
			r.targets.Protein = c.ProteinTarget
		}
		if !validTargets(r.targets) {
			return errBadChange
		}
		return nil
	}

	return errBadChange
}

// update copies the stated fields of c into e.
//
// Amounts, for a 380g pizza:
//
//	"i ate half"      portion 0.5   -> 190g, whole stays 380g
//	"it was 32 cm"    whole 676     -> portion is kept
//	"i ate 200g"      eaten 200     -> exactly 200g
func update(e *food.Entry, c food.Change) {
	if c.EatenGrams > 0 && (c.WholeGrams <= 0 || c.Portion <= 0) {
		e.WholeGrams, e.Portion = c.EatenGrams, 1
	} else {
		setIf(&e.WholeGrams, c.WholeGrams)
		setIf(&e.Portion, c.Portion)
	}

	if c.Name != "" {
		e.Name = c.Name
	}
	if c.Source != "" {
		e.Source = c.Source
	}

	// Nutrition comes as a pair: 0g protein is a real value, 0 kcal alone is not stated.
	if c.KcalPer100g > 0 || c.ProteinPer100g > 0 {
		e.KcalPer100g, e.ProteinPer100g = c.KcalPer100g, c.ProteinPer100g
	}

	// An old guess like "whole pizza" is wrong once the amount changes.
	if hasAmount(c) || c.Portion > 0 {
		e.Assumed = c.Assumed
	}
}

func setIf(dst *float64, v float64) {
	if v > 0 {
		*dst = v
	}
}

func validate(e food.Entry) error {
	ok := e.Name != "" &&
		within(e.WholeGrams, maxGrams) && within(e.Portion, maxPortion) && within(e.Grams(), maxGrams) &&
		e.KcalPer100g >= 0 && e.KcalPer100g <= maxKcalPer100g &&
		e.ProteinPer100g >= 0 && e.ProteinPer100g <= maxProteinPer100g
	if !ok {
		return errBadChange
	}

	return nil
}

func validTargets(t food.Targets) bool {
	return within(t.Kcal, maxKcalTarget) && within(t.Protein, maxProteinTarget)
}

// within reports whether v is in (0, limit]. NaN is not.
func within(v, limit float64) bool { return v > 0 && v <= limit }

func indexOf(entries []food.Entry, id int64) int {
	return slices.IndexFunc(entries, func(e food.Entry) bool { return e.ID == id })
}
