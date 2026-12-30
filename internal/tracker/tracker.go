// Package tracker keeps each user's daily tab: it turns parsed messages into
// entries and does all the math.
package tracker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"calcnt/internal/food"
	"calcnt/internal/parser"
	"calcnt/internal/store"
)

var (
	// ErrProcessed means the message was already counted; stay silent.
	ErrProcessed = store.ErrProcessed
	// ErrNoQuestion means the pressed button belongs to an old question.
	ErrNoQuestion = store.ErrNoPending
	// ErrOtherDay means the user replied to an entry from a previous day.
	ErrOtherDay = errors.New("entry belongs to another day")
	// ErrNothingToUndo means today has no entries.
	ErrNothingToUndo = errors.New("nothing to undo")
	// ErrBadTimezone means the timezone name is unknown.
	ErrBadTimezone = errors.New("unknown timezone")
	// ErrBadTargets means a target is out of range.
	ErrBadTargets = errors.New("targets out of range")
)

// maxSavedFoods limits how many names are sent along with each message.
const maxSavedFoods = 100

// messageParser turns a message into changes. An API client could replace agy.
type messageParser interface {
	Parse(ctx context.Context, req parser.Request) (parser.Result, error)
}

type Tracker struct {
	store    *store.Store
	parser   messageParser
	timezone string // for new users
}

func New(s *store.Store, p messageParser, timezone string) (*Tracker, error) {
	if _, err := loadZone(timezone); err != nil {
		return nil, err
	}

	return &Tracker{store: s, parser: p, timezone: timezone}, nil
}

// Message is what a user sent.
type Message struct {
	UserID  int64
	Ref     food.MessageRef
	SentAt  time.Time // decides the day, so a backlog lands on the right one
	Text    string
	Photo   []byte           // JPEG, nil for text messages
	ReplyTo *food.MessageRef // the message this one replies to
}

// Outcome is what changed, plus the day's new totals.
type Outcome struct {
	Added     []food.Entry
	Edited    []food.Entry
	Deleted   []food.Entry
	Questions []string
	ChoiceID  int64    // set when the question is "add another or replace?"
	Dropped   []string // names from an earlier question that was never answered
	Note      string
	Day       Day
}

// Day is a user's tab for one day.
type Day struct {
	Entries []food.Entry
	Kcal    float64
	Protein float64
	Targets food.Targets
}

func newDay(entries []food.Entry, targets food.Targets) Day {
	d := Day{Entries: entries, Targets: targets}
	for _, e := range entries {
		d.Kcal += e.Kcal()
		d.Protein += e.Protein()
	}

	return d
}

// tab is the user's state at one moment.
type tab struct {
	user    food.User
	day     string
	entries []food.Entry
	saved   []food.Saved
	pending *food.Pending
}

func (t *Tracker) open(ctx context.Context, userID int64, at time.Time) (tab, error) {
	user, err := t.store.User(ctx, userID, t.timezone)
	if err != nil {
		return tab{}, err
	}

	zone, err := loadZone(user.Timezone)
	if err != nil {
		return tab{}, err
	}

	day := dayOf(at, zone)
	entries, err := t.store.Entries(ctx, userID, day)
	if err != nil {
		return tab{}, err
	}

	saved, err := t.store.SavedFoods(ctx, userID, maxSavedFoods)
	if err != nil {
		return tab{}, err
	}

	pending, err := t.store.Pending(ctx, userID, day)
	return tab{user: user, day: day, entries: entries, saved: saved, pending: pending}, err
}

// Handle parses a message and applies it.
func (t *Tracker) Handle(ctx context.Context, m Message) (Outcome, error) {
	// Check before parsing: a redelivered message should not cost a model call.
	done, err := t.store.Processed(ctx, m.Ref)
	if err != nil {
		return Outcome{}, err
	}
	if done {
		return Outcome{}, ErrProcessed
	}

	tb, err := t.open(ctx, m.UserID, m.SentAt)
	if err != nil {
		return Outcome{}, err
	}

	replyTo, err := t.replyTargets(ctx, m, tb.entries)
	if err != nil {
		return Outcome{}, err
	}

	res, err := t.parser.Parse(ctx, parser.Request{
		Text:    m.Text,
		Photo:   m.Photo,
		Entries: tb.entries,
		Saved:   tb.saved,
		Pending: tb.pending,
		ReplyTo: replyTo,
	})
	if err != nil {
		return Outcome{}, fmt.Errorf("parse: %w", err)
	}

	// Without a label photo, a "label" value is made up and must not be remembered.
	if m.Photo == nil && !waitsForLabel(tb.pending) {
		dropLabelClaims(res.Changes)
	}

	out, err := t.apply(ctx, tb, res.Changes, &store.Commit{Message: &m.Ref}, m.Text)
	if err != nil {
		return Outcome{}, err
	}
	out.Note = res.Note

	// Say so when a question went unanswered, so nothing disappears silently.
	if tb.pending != nil && res.Answer == parser.AnswerNo {
		for _, c := range tb.pending.Changes {
			out.Dropped = append(out.Dropped, c.Name)
		}
	}

	return out, nil
}

// waitsForLabel reports whether an earlier label photo still needs an answer.
func waitsForLabel(p *food.Pending) bool {
	isLabel := func(c food.Change) bool { return c.Source == food.SourceLabel }
	return p != nil && slices.ContainsFunc(p.Changes, isLabel)
}

// dropLabelClaims makes new food an estimate and leaves edited entries as they were.
func dropLabelClaims(changes []food.Change) {
	for i := range changes {
		if changes[i].Source == food.SourceLabel {
			changes[i].Source = ""
		}
	}
}

// replyTargets returns today's entries behind the message being replied to.
func (t *Tracker) replyTargets(ctx context.Context, m Message, today []food.Entry) ([]int64, error) {
	if m.ReplyTo == nil {
		return nil, nil
	}

	linked, err := t.store.Linked(ctx, m.UserID, *m.ReplyTo)
	if err != nil || len(linked) == 0 {
		return nil, err
	}

	isOld := func(id int64) bool { return indexOf(today, id) < 0 }
	linked = slices.DeleteFunc(linked, isOld)
	if len(linked) == 0 {
		return nil, ErrOtherDay
	}

	return linked, nil
}

// Choice answers "add another or replace?".
type Choice string

const (
	ChoiceAdd     Choice = "add"
	ChoiceReplace Choice = "replace"
)

// Choose applies a button press to the open question.
func (t *Tracker) Choose(ctx context.Context, userID, pendingID int64, choice Choice, at time.Time) (Outcome, error) {
	tb, err := t.open(ctx, userID, at)
	if err != nil {
		return Outcome{}, err
	}
	if tb.pending == nil || tb.pending.ID != pendingID {
		return Outcome{}, ErrNoQuestion
	}

	changes := slices.Clone(tb.pending.Changes)
	for i := range changes {
		c := &changes[i]
		c.Question = ""

		if choice == ChoiceReplace {
			c.Action = food.ActionEdit
			continue
		}
		c.EntryID = 0 // no longer a suspected duplicate
	}

	return t.apply(ctx, tb, changes, &store.Commit{Answers: pendingID}, "")
}

// Today returns the current tab.
func (t *Tracker) Today(ctx context.Context, userID int64, at time.Time) (Day, error) {
	tb, err := t.open(ctx, userID, at)
	return newDay(tb.entries, tb.user.Targets), err
}

// Undo removes today's latest entry.
func (t *Tracker) Undo(ctx context.Context, userID int64, ref food.MessageRef, at time.Time) (Outcome, error) {
	tb, err := t.open(ctx, userID, at)
	if err != nil {
		return Outcome{}, err
	}
	if len(tb.entries) == 0 {
		return Outcome{}, ErrNothingToUndo
	}

	last := tb.entries[len(tb.entries)-1]
	remove := []food.Change{{Action: food.ActionDelete, EntryID: last.ID}}

	return t.apply(ctx, tb, remove, &store.Commit{Message: &ref}, "")
}

// SetTargets changes the daily goals.
func (t *Tracker) SetTargets(ctx context.Context, userID int64, targets food.Targets, at time.Time) (Day, error) {
	if !validTargets(targets) {
		return Day{}, ErrBadTargets
	}

	tb, err := t.open(ctx, userID, at)
	if err != nil {
		return Day{}, err
	}

	return newDay(tb.entries, targets), t.store.SetTargets(ctx, userID, targets)
}

// SetTimezone changes when the user's day starts, e.g. "Europe/Stockholm".
func (t *Tracker) SetTimezone(ctx context.Context, userID int64, name string) error {
	if _, err := loadZone(name); err != nil {
		return err
	}
	if _, err := t.store.User(ctx, userID, t.timezone); err != nil {
		return err
	}

	return t.store.SetTimezone(ctx, userID, name)
}

// Link lets later replies to this message target its entries.
func (t *Tracker) Link(ctx context.Context, ref food.MessageRef, entries []food.Entry) error {
	ids := make([]int64, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.ID)
	}

	return t.store.Link(ctx, ref, ids)
}

// apply resolves the changes, saves them and returns the new totals.
func (t *Tracker) apply(ctx context.Context, tb tab, changes []food.Change, c *store.Commit, text string) (Outcome, error) {
	changes, err := fillSaved(tb.saved, changes)
	if err != nil {
		return Outcome{}, err
	}

	r, err := resolve(tb.entries, tb.user.Targets, changes)
	if err != nil {
		return Outcome{}, err
	}

	c.UserID, c.Day = tb.user.ID, tb.day
	c.Added, c.Edited = r.added, r.edited
	for _, e := range r.deleted {
		c.Deleted = append(c.Deleted, e.ID)
	}
	if r.targets != tb.user.Targets {
		c.Targets = &r.targets
	}
	if len(r.open) > 0 {
		c.Pending = &food.Pending{Text: text, Changes: r.open}
	}

	if err := t.store.Save(ctx, c); err != nil {
		return Outcome{}, err
	}

	out := Outcome{Added: c.Added, Edited: c.Edited, Deleted: r.deleted}
	for _, o := range r.open {
		out.Questions = append(out.Questions, o.Question)
	}
	if len(r.open) > 0 && !slices.ContainsFunc(r.open, needsText) {
		out.ChoiceID = c.Pending.ID
	}

	entries, err := t.store.Entries(ctx, tb.user.ID, tb.day)
	out.Day = newDay(entries, r.targets)

	return out, err
}
