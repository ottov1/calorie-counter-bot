package store

import (
	"context"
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
