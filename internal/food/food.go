// Package food holds the domain types shared by all layers.
package food

const (
	DefaultKcalTarget    = 1800
	DefaultProteinTarget = 100

	gramsPerUnit = 100 // labels state nutrition per 100g
)

// Source says where the nutrition values came from.
type Source string

const (
	SourceLabel    Source = "label"
	SourceEstimate Source = "estimate"
	SourceSaved    Source = "saved" // copied from an earlier label
)

// Unnamed is the name of a label photo that doesn't show the product.
const Unnamed = "Unnamed"

// Saved is a food whose label the user photographed before.
type Saved struct {
	ID             int64
	Name           string
	KcalPer100g    float64
	ProteinPer100g float64
}

// Entry is one food eaten. Nutrition is per 100g; totals are computed.
type Entry struct {
	ID             int64
	Name           string
	WholeGrams     float64 // the full item, e.g. a 380g pizza
	Portion        float64 // share eaten, e.g. 0.5
	KcalPer100g    float64
	ProteinPer100g float64
	Source         Source
	Assumed        string // what was guessed, e.g. "whole pizza, 24 cm"
}

func (e Entry) Grams() float64   { return e.WholeGrams * e.Portion }
func (e Entry) Kcal() float64    { return e.Grams() * e.KcalPer100g / gramsPerUnit }
func (e Entry) Protein() float64 { return e.Grams() * e.ProteinPer100g / gramsPerUnit }

// Weight is the user's body weight on one day.
type Weight struct {
	Day string // "2026-12-30"
	Kg  float64
}

// Targets are the daily goals.
type Targets struct {
	Kcal    float64
	Protein float64
}

type User struct {
	ID       int64
	Targets  Targets
	Timezone string
}

// MessageRef identifies a chat message.
type MessageRef struct {
	ChatID    int64
	MessageID int64
}

type Action string

const (
	ActionAdd    Action = "add"
	ActionEdit   Action = "edit"
	ActionDelete Action = "delete"
	ActionTarget Action = "target"
	ActionWeight Action = "weight"
)

// Change is one thing a message asks for. Zero values mean "not stated".
type Change struct {
	Action         Action  `json:"action"`
	EntryID        int64   `json:"entry_id,omitempty"` // for edit and delete
	FoodID         int64   `json:"food_id,omitempty"`  // saved food to copy nutrition from
	Name           string  `json:"name,omitempty"`
	EatenGrams     float64 `json:"eaten_grams,omitempty"`
	WholeGrams     float64 `json:"whole_grams,omitempty"`
	Portion        float64 `json:"portion,omitempty"`
	KcalPer100g    float64 `json:"kcal_per_100g,omitempty"`
	ProteinPer100g float64 `json:"protein_per_100g,omitempty"`
	Source         Source  `json:"source,omitempty"`
	Assumed        string  `json:"assumed,omitempty"`
	Question       string  `json:"question,omitempty"` // set when the user must clarify
	KcalTarget     float64 `json:"kcal_target,omitempty"`
	ProteinTarget  float64 `json:"protein_target,omitempty"`
	WeightKg       float64 `json:"weight_kg,omitempty"` // body weight
}

// Pending holds changes waiting for the user's answer.
type Pending struct {
	ID      int64
	Text    string // the message that caused the question
	Changes []Change
}
