package bot

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"calcnt/internal/food"
	"calcnt/internal/tracker"
)

const (
	textHelp = `Send me what you eat:
• "100g cheese" or "2 eggs and 25g almonds"
• a photo of a nutrition label, with the amount as caption: "50g"
• a photo of your meal

I remember labels: after one photo, "60g <name>" is enough.

To fix the latest entry, just write it: "i ate half of it", "it was 40g". For an older one from today use its number, "change 2 to 100 grams", or reply to its message.

/today – food and totals
/weight – weight trend. To save it, write "weight 78.3 kg"
/delete 3 – remove entry 3 of that list
/undo – remove the latest entry
/labels – labels I remember
/forget 2 – forget label 2 of that list
/target 1800 100 – daily kcal and protein
/timezone Europe/Stockholm

A new day starts at 02:00.`

	textFailed         = "Something went wrong, nothing was saved. Please send it again."
	textNoFood         = "I found no food or correction in that."
	textOneByOne       = "One photo at a time, please. Nothing was saved."
	textNoFiles        = "Please send it as a photo, not as a file."
	textUnsupported    = "I only understand text and photos."
	textNoEdits        = `I don't see edited messages. Send the fix as a new message, e.g. "it was 40g".`
	textUnknownCommand = "Unknown command. Try /help."
	textDeleteUsage    = "Usage: /delete 3, or /delete 3 5 for several"
	textNoLabels       = "No labels yet. Send a photo of a nutrition label and I'll remember it."
	textForgetUsage    = "Usage: /forget 2, or /forget 2 4 for several"
	textWeightUsage    = "Usage: /weight 78.3 (kg), or /weight for the trend"
	textNoWeight       = `No weight in the last 4 weeks. Send e.g. "weight 78.3 kg".`
	textTargetUsage    = "Usage: /target 1800 100 (kcal, then grams of protein)"
	textTimezoneUsage  = "Usage: /timezone Europe/Stockholm"

	nameHint = "What is it called? I'll remember it for next time."
	fixHint  = `Wrong amount? Write e.g. "half" or "300g".`
	fixOneOf = `Wrong amount? Write e.g. "%[1]d half" or "%[1]d: 300g".`

	wholePortion = 1
	smallAmount  = 10 // below this, show one decimal
)

var errorTexts = map[error]string{
	tracker.ErrOtherDay:      "That entry is from another day. I can only change today's.",
	tracker.ErrNothingToUndo: "Nothing logged today.",
	tracker.ErrNoSuchNumber:  "That number is not in the list, nothing was removed. See /today or /labels.",
	tracker.ErrBadTimezone:   "I don't know that timezone. " + textTimezoneUsage,
	tracker.ErrBadWeight:     "That weight looks wrong, nothing was saved. " + textWeightUsage,
	tracker.ErrBadTargets:    "Those goals look wrong. " + textTargetUsage,
}

// rootOf finds the known error inside a wrapped one.
func rootOf(err error) error {
	for known := range errorTexts {
		if errors.Is(err, known) {
			return known
		}
	}

	return nil
}

func strangerText(userID int64) string {
	return fmt.Sprintf("This bot is private. To get access, ask its owner to add your ID: %d", userID)
}

// outcomeText lists what changed, then the totals:
//
//   - 1. Cheese, 100g: ~402 kcal, ~25g protein
//
//     Today: 402/1800 kcal (1398 left)
//     Protein: 25/100g (75 left)
//
// A delete shifts the numbers, so then the whole list follows.
func outcomeText(o tracker.Outcome) string {
	var lines []string
	unnamed := false

	for _, e := range o.Added {
		lines = append(lines, "+ "+numberedText(o.Day, e))
		unnamed = unnamed || e.Name == food.Unnamed
	}
	if len(o.Added) > 1 {
		lines = append(lines, mealText(o.Added))
	}
	for _, e := range o.Edited {
		lines = append(lines, "✎ "+numberedText(o.Day, e))
	}
	for _, e := range o.Deleted {
		lines = append(lines, removedText(e))
	}

	if o.WeightKg > 0 {
		lines = append(lines, weightText(o.WeightKg))
	}

	if o.Note != "" {
		lines = append(lines, "Note: "+o.Note)
	}
	if hint := amountHint(o); hint != "" {
		lines = append(lines, hint)
	}
	if unnamed {
		lines = append(lines, nameHint)
	}
	for _, name := range o.Dropped {
		lines = append(lines, "Not saved: "+name+" (my question wasn't answered)")
	}
	lines = append(lines, o.Questions...)

	if len(lines) == 0 {
		lines = append(lines, textNoFood)
	}

	totals := summaryText(o.Day)
	if len(o.Deleted) > 0 {
		totals = dayText(o.Day)
	}

	return strings.Join(lines, "\n") + "\n\n" + totals
}

// mealText sums up food added together: "= ~730 kcal, ~17g protein".
func mealText(added []food.Entry) string {
	approx := ""
	var kcal, protein float64

	for _, e := range added {
		kcal += e.Kcal()
		protein += e.Protein()
		approx = max(approx, approxMark(e)) // one estimate makes the sum an estimate
	}

	return fmt.Sprintf("= %s%s kcal, %s%sg protein", approx, number(kcal), approx, number(protein))
}

// amountHint says how to fix a guessed amount, or returns "". A bare "half" means
// the latest entry, so among several foods the hint names a guessed one.
func amountHint(o tracker.Outcome) string {
	at := slices.IndexFunc(o.Added, func(e food.Entry) bool { return e.Assumed != "" })
	if at < 0 {
		return ""
	}
	if len(o.Added) == 1 {
		return fixHint
	}

	return fmt.Sprintf(fixOneOf, numberOf(o.Day, o.Added[at]))
}

// numberedText puts the entry's number in front, for "change 2 to 100g".
func numberedText(d tracker.Day, e food.Entry) string {
	return fmt.Sprintf("%d. %s", numberOf(d, e), entryText(e))
}

// numberOf returns the entry's place in the /today list, starting at 1.
func numberOf(d tracker.Day, e food.Entry) int {
	return 1 + slices.IndexFunc(d.Entries, func(other food.Entry) bool { return other.ID == e.ID })
}

func weightText(kg float64) string {
	return fmt.Sprintf("Weight: %.1f kg. /weight shows the trend.", kg)
}

// trendText shows weekly averages, because single days are mostly water:
//
//	Today: 78.3 kg
//	7-day average: 78.6 kg (-0.4 vs the week before)
//
//	Eaten: 1840 kcal/day (19 days logged)
//	Estimated burn: ~2280 kcal/day (±150)
func trendText(t *tracker.Trend) string {
	if t == nil {
		return textNoWeight
	}

	when := t.Latest.Day
	if t.LatestToday {
		when = "Today"
	}
	lines := []string{fmt.Sprintf("%s: %.1f kg", when, t.Latest.Kg)}

	if t.WeekKg > 0 {
		week := fmt.Sprintf("7-day average: %.1f kg", t.WeekKg)
		if t.WeekChange != nil {
			week += fmt.Sprintf(" (%+.1f vs the week before)", *t.WeekChange)
		}
		lines = append(lines, week)
	}

	if t.Burn == nil {
		return strings.Join(append(lines, "", fmt.Sprintf(
			"To estimate your daily burn I need:\n• weigh-ins: %d of %d\n• days between first and last: %d of %d\n• days with food logged: %d of %d",
			t.WeighIns, tracker.MinBurnWeighIns, t.Days, tracker.MinBurnDays, t.FoodDays, tracker.MinBurnFoodDays)), "\n")
	}

	return strings.Join(append(lines, "",
		fmt.Sprintf("Eaten: %.0f kcal/day (%d days logged)", t.Burn.Intake, t.FoodDays),
		fmt.Sprintf("Estimated burn: ~%.0f kcal/day (±%.0f)", tens(t.Burn.Kcal), tens(t.Burn.Margin)),
	), "\n")
}

// tens rounds to 10, so an estimate doesn't look exact.
func tens(v float64) float64 { return math.Round(v/10) * 10 }

func removedText(e tracker.Removed) string {
	text := "− " + e.Name + " removed"
	if e.LabelKept {
		text += " (label kept, see /labels)"
	}

	return text
}

// dayText numbers the entries, to edit or delete them by.
func dayText(d tracker.Day) string {
	if len(d.Entries) == 0 {
		return "Nothing logged today.\n\n" + summaryText(d)
	}

	lines := make([]string, 0, len(d.Entries))
	for _, e := range d.Entries {
		lines = append(lines, numberedText(d, e))
	}

	return strings.Join(lines, "\n") + "\n\n" + summaryText(d)
}

// forgottenText shows the list again, because the numbers have shifted.
func forgottenText(gone, left []food.Saved) string {
	lines := make([]string, 0, len(gone))
	for _, l := range gone {
		lines = append(lines, "− "+l.Name+" label forgotten")
	}

	return strings.Join(lines, "\n") + "\n\n" + labelsText(left)
}

// labelsText numbers the labels for /forget.
func labelsText(labels []food.Saved) string {
	if len(labels) == 0 {
		return textNoLabels
	}

	lines := []string{"Remembered labels, per 100g:"}
	for i, l := range labels {
		lines = append(lines, fmt.Sprintf("%d. %s: %s kcal, %sg protein", i+1, l.Name, number(l.KcalPer100g), number(l.ProteinPer100g)))
	}

	return strings.Join(lines, "\n")
}

// approxMark returns "~" for everything not based on a label.
func approxMark(e food.Entry) string {
	if e.Source == food.SourceLabel || e.Source == food.SourceSaved {
		return ""
	}

	return "~"
}

func entryText(e food.Entry) string {
	approx := approxMark(e)

	amount := number(e.Grams()) + "g"
	if e.Portion != wholePortion {
		amount += fmt.Sprintf(" (%s × %sg)", strconv.FormatFloat(e.Portion, 'g', 2, 64), number(e.WholeGrams))
	}
	if e.Assumed != "" {
		amount += " (" + e.Assumed + ")"
	}
	if e.Source == food.SourceSaved {
		amount += " (your label)"
	}

	return fmt.Sprintf("%s, %s: %s%s kcal, %s%sg protein", e.Name, amount, approx, number(e.Kcal()), approx, number(e.Protein()))
}

func summaryText(d tracker.Day) string {
	return fmt.Sprintf("Today: %.0f/%.0f kcal (%s)\nProtein: %.0f/%.0fg (%s)",
		d.Kcal, d.Targets.Kcal, leftText(d.Targets.Kcal-d.Kcal),
		d.Protein, d.Targets.Protein, leftText(d.Targets.Protein-d.Protein))
}

func leftText(left float64) string {
	if left < 0 {
		return fmt.Sprintf("%.0f over", -left)
	}

	return fmt.Sprintf("%.0f left", left)
}

// number keeps one decimal for small values: 5.3, but 145.
func number(v float64) string {
	if v < smallAmount {
		return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0")
	}

	return strconv.FormatFloat(v, 'f', 0, 64)
}
