package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"calcnt/internal/food"
)

func TestCopiedDatabase(t *testing.T) {
	const liveBot, devBot, user = 10, 20, 1
	ctx := context.Background()

	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.User(ctx, user, "UTC"); err != nil {
		t.Fatal(err)
	}

	// Saved before the file knew its bot, like the first live database.
	ref := food.MessageRef{ChatID: user, MessageID: 12}
	c := &Commit{UserID: user, Day: "2026-01-01", Message: ref, Added: []food.Entry{{Name: "Cheese", WholeGrams: 1, Portion: 1}}}
	if err := s.Save(ctx, c); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		bot  int64
		want bool
	}{
		{liveBot, true}, // first start after the update
		{liveBot, true}, // restart
		{devBot, false}, // copied to another bot
	}
	for _, step := range steps {
		if err := s.UseBot(ctx, step.bot); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Processed(ctx, ref); err != nil || got != step.want {
			t.Errorf("bot %d: message 12 known = %v, want %v (err %v)", step.bot, got, step.want, err)
		}
	}

	if entries, err := s.Entries(ctx, user, "2026-01-01"); err != nil || len(entries) != 1 {
		t.Errorf("entries = %v, err = %v; the food log must stay", entries, err)
	}
}

// A file from before the labels table: they lived in entries.
func TestLabelsAreMovedOnce(t *testing.T) {
	const alice, bob = 1, 2
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")

	open := func() *Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	s := open()
	for _, user := range []int64{alice, bob} {
		if _, err := s.User(ctx, user, "UTC"); err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.db.Exec(`
		DROP TABLE labels;
		PRAGMA user_version = 0;
		INSERT INTO entries (id, user_id, day, name, whole_grams, portion, kcal_per_100g, protein_per_100g, source, assumed) VALUES
			(1, 1, '2026-01-01', 'Солети',  60, 1, 300, 10, 'label', ''),
			(2, 1, '2026-01-02', 'СОЛЕТИ',  60, 1, 370, 12, 'label', ''),
			(3, 1, '2026-01-02', 'Unnamed', 60, 1, 500, 10, 'label', ''),
			(4, 1, '2026-01-02', 'Cheese',  60, 1, 400, 25, 'estimate', ''),
			(5, 2, '2026-01-02', 'Солети',  60, 1, 350, 11, 'label', '')`)
	if err := errors.Join(err, s.Close()); err != nil {
		t.Fatal(err)
	}

	want := map[int64]food.Saved{
		alice: {ID: 2, Name: "СОЛЕТИ", KcalPer100g: 370, ProteinPer100g: 12},
		bob:   {ID: 5, Name: "Солети", KcalPer100g: 350, ProteinPer100g: 11},
	}
	s = open()
	for user, label := range want {
		if got, err := s.Labels(ctx, user); err != nil || len(got) != 1 || got[0] != label {
			t.Errorf("user %d: labels = %+v, err = %v, want %+v", user, got, err, label)
		}
	}

	// A forgotten label must not come back at the next start.
	forget := &Commit{UserID: alice, Message: food.MessageRef{ChatID: alice, MessageID: 1}, Forgot: []int64{2}}
	if err := errors.Join(s.Save(ctx, forget), s.Close()); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.Close()
	if got, err := s.Labels(ctx, alice); err != nil || len(got) != 0 {
		t.Errorf("after restart: labels = %+v, err = %v", got, err)
	}
}
