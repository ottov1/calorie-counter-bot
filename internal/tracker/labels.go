package tracker

import (
	"slices"
	"strings"

	"calcnt/internal/food"
)

// labelChanges returns the labels to remember and the IDs of those to forget.
//
//	label photo             -> remember it
//	"this was Grissini"     -> move the label to the new name
//	"the label says 350"    -> update it
//	"it was 40g", "delete"  -> the label stays as it is
func labelChanges(tb tab, r resolved) (learn []food.Saved, forget []int64) {
	for _, e := range r.added {
		if isLabel(e) {
			learn = append(learn, labelOf(e))
		}
	}

	for _, e := range r.edited {
		old := tb.entries[indexOf(tb.entries, e.ID)]

		// Without a change to the label itself, a forgotten one must not come back.
		if !isLabel(e) || (old.Source == e.Source && labelOf(old) == labelOf(e)) {
			continue
		}
		learn = append(learn, labelOf(e))

		if renamed := !strings.EqualFold(old.Name, e.Name); renamed && isLabel(old) {
			if at := findLabel(tb.saved, old); at >= 0 {
				forget = append(forget, tb.saved[at].ID)
			}
		}
	}

	return learn, forget
}

// removed notes which deleted entries leave a label behind.
func removed(saved []food.Saved, deleted []food.Entry) []Removed {
	var list []Removed
	for _, e := range deleted {
		list = append(list, Removed{Name: e.Name, LabelKept: isLabel(e) && findLabel(saved, e) >= 0})
	}

	return list
}

// isLabel reports whether the entry was read from a label and has a name to find it by.
func isLabel(e food.Entry) bool { return e.Source == food.SourceLabel && e.Name != food.Unnamed }

func labelOf(e food.Entry) food.Saved {
	return food.Saved{Name: e.Name, KcalPer100g: e.KcalPer100g, ProteinPer100g: e.ProteinPer100g}
}

// findLabel finds the label this entry created, unless a newer photo replaced it.
func findLabel(saved []food.Saved, e food.Entry) int {
	return slices.IndexFunc(saved, func(l food.Saved) bool {
		return strings.EqualFold(l.Name, e.Name) && l.KcalPer100g == e.KcalPer100g && l.ProteinPer100g == e.ProteinPer100g
	})
}
