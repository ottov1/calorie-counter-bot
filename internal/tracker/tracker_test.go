package tracker

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"calcnt/internal/food"
	"calcnt/internal/parser"
	"calcnt/internal/store"
)

const (
	alice = int64(1)
	bob   = int64(2)
)

var noon = time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

// scripted returns prepared results instead of asking a model.
type scripted struct {
	next  parser.Result
	err   error
	last  parser.Request
	calls int
}

func (s *scripted) Parse(_ context.Context, req parser.Request) (parser.Result, error) {
	s.calls++
	s.last = req
	return s.next, s.err
}

type fixture struct {
	*testing.T
	tracker *Tracker
	parser  *scripted
	lastID  int64
}

func setup(t *testing.T) *fixture {
	t.Helper()

	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	p := &scripted{}
	tr, err := New(db, p, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}

	return &fixture{T: t, tracker: tr, parser: p}
}

func (f *fixture) message(user int64, at time.Time) Message {
	f.lastID++
	return Message{UserID: user, Ref: food.MessageRef{ChatID: user, MessageID: f.lastID}, SentAt: at, Text: "x"}
}

func (f *fixture) say(user int64, at time.Time, changes ...food.Change) Outcome {
	f.Helper()

	f.parser.next = parser.Result{Changes: changes, Answer: parser.AnswerNone}
	out, err := f.tracker.Handle(context.Background(), f.message(user, at))
	if err != nil {
		f.Fatal(err)
	}

	return out
}

func (f *fixture) wantTotals(d Day, kcal, protein float64) {
	f.Helper()

	if math.Abs(d.Kcal-kcal) > 0.01 || math.Abs(d.Protein-protein) > 0.01 {
		f.Fatalf("totals = %.2f kcal, %.2fg; want %.2f, %.2f", d.Kcal, d.Protein, kcal, protein)
	}
}

func cheese(grams float64) food.Change {
	return food.Change{Action: food.ActionAdd, Name: "Cheese", EatenGrams: grams, KcalPer100g: 400, ProteinPer100g: 25}
}

func TestDayOf(t *testing.T) {
	berlin, err := loadZone("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		at   time.Time
		want string
	}{
		{"01:59 is still yesterday", time.Date(2026, 1, 2, 1, 59, 59, 0, berlin), "2026-01-01"},
		{"02:00 is today", time.Date(2026, 1, 2, 2, 0, 0, 0, berlin), "2026-01-02"},
		{"uses the user's zone", time.Date(2026, 6, 10, 23, 30, 0, 0, time.UTC), "2026-06-10"},
		{"clocks forward, 01:59", time.Date(2026, 3, 29, 0, 59, 0, 0, time.UTC), "2026-03-28"},
		{"clocks forward, 03:00", time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC), "2026-03-29"},
		{"clocks back, 01:59", time.Date(2026, 10, 24, 23, 59, 0, 0, time.UTC), "2026-10-24"},
		{"clocks back, first 02:00", time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC), "2026-10-25"},
	}
	for _, tt := range tests {
		if got := dayOf(tt.at, berlin); got != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestTotalsResetAtTwo(t *testing.T) {
	f := setup(t)
	lateNight := time.Date(2026, 6, 10, 23, 59, 0, 0, time.UTC) // 01:59 in Berlin

	f.wantTotals(f.say(alice, noon, cheese(100)).Day, 400, 25)
	f.wantTotals(f.say(alice, lateNight, cheese(50)).Day, 600, 37.5)
	f.wantTotals(f.say(alice, lateNight.Add(time.Minute), cheese(10)).Day, 40, 2.5)
}

func TestUsersAreIsolated(t *testing.T) {
	f := setup(t)
	entry := f.say(alice, noon, cheese(100)).Added[0]
	f.wantTotals(f.say(bob, noon, cheese(10)).Day, 40, 2.5)

	// Even if the model invents Alice's entry ID, Bob can't touch it.
	f.parser.next = parser.Result{Changes: []food.Change{{Action: food.ActionDelete, EntryID: entry.ID}}}
	if _, err := f.tracker.Handle(context.Background(), f.message(bob, noon)); !errors.Is(err, errBadChange) {
		t.Fatalf("err = %v, want errBadChange", err)
	}

	day, err := f.tracker.Today(context.Background(), alice, noon)
	if err != nil {
		t.Fatal(err)
	}
	f.wantTotals(day, 400, 25)
}

func TestCorrections(t *testing.T) {
	f := setup(t)
	pizza := f.say(alice, noon, food.Change{Action: food.ActionAdd, Name: "Pizza", WholeGrams: 400, Portion: 1,
		KcalPer100g: 250, ProteinPer100g: 10, Assumed: "whole pizza"}).Added[0]
	edit := func(c food.Change) food.Change {
		c.Action, c.EntryID = food.ActionEdit, pizza.ID
		return c
	}

	half := f.say(alice, noon, edit(food.Change{Portion: 0.5}))
	f.wantTotals(half.Day, 500, 20)
	if half.Edited[0].Assumed != "" {
		t.Error("the old guess should be gone after a correction")
	}

	// Half again is still half of the original.
	f.wantTotals(f.say(alice, noon, edit(food.Change{Portion: 0.5})).Day, 500, 20)
	// A new size keeps the share.
	f.wantTotals(f.say(alice, noon, edit(food.Change{WholeGrams: 800})).Day, 1000, 40)
	// An exact weight replaces both.
	f.wantTotals(f.say(alice, noon, edit(food.Change{EatenGrams: 100})).Day, 250, 10)

	f.wantTotals(f.say(alice, noon, food.Change{Action: food.ActionDelete, EntryID: pizza.ID}).Day, 0, 0)
}

func TestRedeliveryCountsOnce(t *testing.T) {
	f := setup(t)
	f.parser.next = parser.Result{Changes: []food.Change{cheese(100)}}
	m := f.message(alice, noon)

	if _, err := f.tracker.Handle(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tracker.Handle(context.Background(), m); !errors.Is(err, ErrProcessed) {
		t.Fatalf("err = %v, want ErrProcessed", err)
	}
	if f.parser.calls != 1 {
		t.Errorf("parser called %d times, want 1", f.parser.calls)
	}
}

func TestSameFoodIsAddedAgain(t *testing.T) {
	f := setup(t)
	again := cheese(40)
	again.EntryID = f.say(alice, noon, cheese(100)).Added[0].ID

	out := f.say(alice, noon, again)
	if len(out.Questions) != 0 || len(out.Added) != 1 {
		t.Fatalf("want a new entry without a question, got %+v", out)
	}
	f.wantTotals(out.Day, 560, 35)
}

func TestMissingAmountIsAsked(t *testing.T) {
	f := setup(t)

	// The complete item is saved, the other waits.
	out := f.say(alice, noon, cheese(100), food.Change{Action: food.ActionAdd, Name: "Almonds", KcalPer100g: 579})
	f.wantTotals(out.Day, 400, 25)
	if len(out.Questions) != 1 {
		t.Fatalf("want one question, got %+v", out)
	}

	// An unrelated message drops the question, and says so.
	f.parser.next = parser.Result{Changes: []food.Change{cheese(10)}, Answer: parser.AnswerNo}
	out, err := f.tracker.Handle(context.Background(), f.message(alice, noon))
	if err != nil {
		t.Fatal(err)
	}
	if f.parser.last.Pending == nil || len(out.Dropped) != 1 || out.Dropped[0] != "Almonds" {
		t.Fatalf("dropped = %v, want Almonds", out.Dropped)
	}
}

func TestReplyTargets(t *testing.T) {
	f := setup(t)
	out := f.say(alice, noon, cheese(100))
	botReply := food.MessageRef{ChatID: alice, MessageID: 999}
	if err := f.tracker.Link(context.Background(), botReply, out.Added); err != nil {
		t.Fatal(err)
	}

	f.parser.next = parser.Result{}
	m := f.message(alice, noon)
	m.ReplyTo = &botReply
	if _, err := f.tracker.Handle(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if got := f.parser.last.ReplyTo; len(got) != 1 || got[0] != out.Added[0].ID {
		t.Fatalf("reply targets = %v", got)
	}

	next := f.message(alice, noon.AddDate(0, 0, 1))
	next.ReplyTo = &botReply
	if _, err := f.tracker.Handle(context.Background(), next); !errors.Is(err, ErrOtherDay) {
		t.Fatalf("err = %v, want ErrOtherDay", err)
	}
}

func TestBadModelOutputSavesNothing(t *testing.T) {
	bad := map[string]food.Change{
		"too heavy":      cheese(50_000),
		"too energetic":  {Action: food.ActionAdd, Name: "X", EatenGrams: 1, KcalPer100g: 5000},
		"no name":        {Action: food.ActionAdd, EatenGrams: 1, KcalPer100g: 50},
		"unknown action": {Action: "eat"},
		"unknown entry":  {Action: food.ActionEdit, EntryID: 77, Portion: 0.5},
	}
	for name, change := range bad {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.parser.next = parser.Result{Changes: []food.Change{cheese(100), change}}
			if _, err := f.tracker.Handle(context.Background(), f.message(alice, noon)); !errors.Is(err, errBadChange) {
				t.Fatalf("err = %v, want errBadChange", err)
			}

			day, err := f.tracker.Today(context.Background(), alice, noon)
			if err != nil {
				t.Fatal(err)
			}
			f.wantTotals(day, 0, 0)
		})
	}
}

// scanned is a label photo of a food.
func (f *fixture) scan(user int64, at time.Time, name string, kcal float64) food.Entry {
	f.Helper()

	f.parser.next = parser.Result{Changes: []food.Change{{Action: food.ActionAdd, Name: name, EatenGrams: 100,
		KcalPer100g: kcal, ProteinPer100g: 10, Source: food.SourceLabel}}}
	m := f.message(user, at)
	m.Photo = []byte("jpeg")
	out, err := f.tracker.Handle(context.Background(), m)
	if err != nil {
		f.Fatal(err)
	}

	return out.Added[0]
}

func TestSavedLabels(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	tomorrow := noon.AddDate(0, 0, 1)

	f.scan(alice, noon, "Солети", 300)
	f.scan(alice, noon, "СОЛЕТИ", 370)
	f.scan(alice, noon, food.Unnamed, 500)

	labels, err := f.tracker.Labels(ctx, alice)
	if err != nil || len(labels) != 1 || labels[0].KcalPer100g != 370 {
		t.Fatalf("labels = %+v, err = %v, want only the newest named one", labels, err)
	}
	newest := labels[0]

	// The model only names the food; wrong numbers from it are overwritten.
	reuse := food.Change{Action: food.ActionAdd, FoodID: newest.ID, EatenGrams: 60, KcalPer100g: 999}
	out := f.say(alice, tomorrow, reuse)
	f.wantTotals(out.Day, 222, 6)
	if out.Added[0].Source != food.SourceSaved {
		t.Errorf("source = %s", out.Added[0].Source)
	}
	if got := f.parser.last.Saved; len(got) != 1 || got[0].ID != newest.ID {
		t.Fatalf("saved = %+v, want only the newest named label", got)
	}

	// Bob neither sees nor can use Alice's label.
	f.parser.next = parser.Result{Changes: []food.Change{reuse}}
	if _, err := f.tracker.Handle(ctx, f.message(bob, tomorrow)); !errors.Is(err, errBadChange) {
		t.Fatalf("err = %v, want errBadChange", err)
	}
	if len(f.parser.last.Saved) != 0 {
		t.Error("Bob got Alice's labels")
	}
}

// labels returns "name kcal" of each remembered label.
func (f *fixture) labels(user int64) string {
	f.Helper()

	list, err := f.tracker.Labels(context.Background(), user)
	if err != nil {
		f.Fatal(err)
	}

	var names []string
	for _, l := range list {
		names = append(names, fmt.Sprintf("%s %.0f", l.Name, l.KcalPer100g))
	}

	return strings.Join(names, ", ")
}

func TestLabelOutlivesFood(t *testing.T) {
	edit := func(e food.Entry, c food.Change) food.Change {
		c.Action, c.EntryID = food.ActionEdit, e.ID
		return c
	}
	tests := []struct {
		name string
		do   func(f *fixture, e food.Entry)
		want string
	}{
		{"delete", func(f *fixture, e food.Entry) {
			out := f.say(alice, noon, food.Change{Action: food.ActionDelete, EntryID: e.ID})
			if !out.Deleted[0].LabelKept {
				f.Error("reply doesn't say the label was kept")
			}
		}, "Солети 370"},
		{"rename", func(f *fixture, e food.Entry) { f.say(alice, noon, edit(e, food.Change{Name: "Grissini"})) }, "Grissini 370"},
		{"fix values", func(f *fixture, e food.Entry) {
			f.say(alice, noon, edit(e, food.Change{KcalPer100g: 350, ProteinPer100g: 10}))
		}, "Солети 350"},
		{"different food", func(f *fixture, e food.Entry) {
			f.say(alice, noon, edit(e, food.Change{Name: "Pretzels", KcalPer100g: 380, Source: food.SourceEstimate}))
		}, "Солети 370"},
		{"rename after newer photo", func(f *fixture, e food.Entry) {
			f.scan(alice, noon, "солети", 400)
			f.say(alice, noon, edit(e, food.Change{Name: "Grissini"}))
		}, "солети 400, Grissini 370"},
		{"amount after forgetting", func(f *fixture, e food.Entry) {
			if _, _, err := f.tracker.Forget(context.Background(), alice, food.MessageRef{ChatID: alice, MessageID: 500}, []int{1}); err != nil {
				f.Fatal(err)
			}
			f.say(alice, noon, edit(e, food.Change{EatenGrams: 40}))
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := setup(t)
			tt.do(f, f.scan(alice, noon, "Солети", 370))
			if got := f.labels(alice); got != tt.want {
				t.Errorf("labels = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestForget(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	for _, name := range []string{"A", "B", "C"} {
		f.scan(alice, noon, name, 100)
	}
	f.scan(bob, noon, "Bob's", 100)

	ref := food.MessageRef{ChatID: alice, MessageID: 500}
	if _, _, err := f.tracker.Forget(ctx, alice, ref, []int{1, 4}); !errors.Is(err, ErrNoSuchNumber) {
		t.Errorf("err = %v, want ErrNoSuchNumber", err)
	}

	gone, left, err := f.tracker.Forget(ctx, alice, ref, []int{2})
	if err != nil || len(gone) != 1 || gone[0].Name != "B" || len(left) != 2 {
		t.Fatalf("gone = %+v, left = %+v, err = %v", gone, left, err)
	}
	if _, _, err := f.tracker.Forget(ctx, alice, ref, []int{1}); !errors.Is(err, ErrProcessed) {
		t.Errorf("redelivered: err = %v, want ErrProcessed", err)
	}

	if a, b := f.labels(alice), f.labels(bob); a != "A 100, C 100" || b != "Bob's 100" {
		t.Errorf("labels: alice %q, bob %q", a, b)
	}
	f.wantTotals(f.say(alice, noon).Day, 300, 30) // the food stays
}

func TestLabelNeedsPhoto(t *testing.T) {
	f := setup(t)
	claim := cheese(100)
	claim.Source = food.SourceLabel
	if got := f.say(alice, noon, claim).Added[0].Source; got != food.SourceEstimate {
		t.Errorf("text message stored as %s", got)
	}

	// Photo first, amount second: still a label.
	f.parser.next = parser.Result{Changes: []food.Change{{Action: food.ActionAdd, Name: "Bar", KcalPer100g: 367, Source: food.SourceLabel}}}
	m := f.message(alice, noon)
	m.Photo = []byte("jpeg")
	if _, err := f.tracker.Handle(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	claim.Name = "Bar"
	if got := f.say(alice, noon, claim).Added[0].Source; got != food.SourceLabel {
		t.Errorf("answered label stored as %s", got)
	}
}

func TestDeleteByNumber(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	for _, grams := range []float64{10, 20, 30, 40} {
		f.say(alice, noon, cheese(grams))
	}
	f.say(bob, noon, cheese(100))

	ref := food.MessageRef{ChatID: alice, MessageID: 500}
	for _, bad := range [][]int{{0}, {-1}, {5}, {1, 5}} {
		if _, err := f.tracker.Delete(ctx, alice, ref, noon, bad); !errors.Is(err, ErrNoSuchNumber) {
			t.Errorf("delete %v: err = %v, want ErrNoSuchNumber", bad, err)
		}
	}

	out, err := f.tracker.Delete(ctx, alice, ref, noon, []int{3, 1, 3})
	if err != nil || len(out.Deleted) != 2 {
		t.Fatalf("deleted = %+v, err = %v", out.Deleted, err)
	}
	f.wantTotals(out.Day, 240, 15) // 20g and 40g are left

	// Numbers have shifted: a redelivered command must not delete the next entry.
	if _, err := f.tracker.Delete(ctx, alice, ref, noon, []int{1}); !errors.Is(err, ErrProcessed) {
		t.Errorf("redelivered: err = %v, want ErrProcessed", err)
	}
}

func TestUndoAndSettings(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.say(alice, noon, cheese(100))
	f.say(alice, noon, cheese(50))

	ref := food.MessageRef{ChatID: alice, MessageID: 500}
	out, err := f.tracker.Undo(ctx, alice, ref, noon)
	if err != nil {
		t.Fatal(err)
	}
	f.wantTotals(out.Day, 400, 25)
	if _, err := f.tracker.Undo(ctx, alice, ref, noon); !errors.Is(err, ErrProcessed) {
		t.Fatalf("redelivered undo: err = %v, want ErrProcessed", err)
	}

	day, err := f.tracker.SetTargets(ctx, alice, food.Targets{Kcal: 2000, Protein: 150}, noon)
	if err != nil || day.Targets.Kcal != 2000 {
		t.Fatalf("targets = %+v, err = %v", day.Targets, err)
	}
	if _, err := f.tracker.SetTargets(ctx, alice, food.Targets{Kcal: math.NaN(), Protein: 1}, noon); !errors.Is(err, ErrBadTargets) {
		t.Errorf("NaN target: err = %v", err)
	}
	if err := f.tracker.SetTimezone(ctx, alice, "Mars/Base"); !errors.Is(err, ErrBadTimezone) {
		t.Errorf("bad zone: err = %v", err)
	}
	if err := f.tracker.SetTimezone(ctx, alice, "America/New_York"); err != nil {
		t.Error(err)
	}
}
