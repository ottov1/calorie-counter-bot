// Package store keeps users, entries and open questions in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	_ "modernc.org/sqlite" // pure Go, no C compiler needed

	"calcnt/internal/food"
)

// ErrProcessed means this message was already saved (Telegram redelivery).
var ErrProcessed = errors.New("message already processed")

const schema = `
-- The bot whose message IDs this file holds. At most one row.
CREATE TABLE IF NOT EXISTS bot (
	id INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS users (
	id             INTEGER PRIMARY KEY,
	kcal_target    REAL NOT NULL,
	protein_target REAL NOT NULL,
	timezone       TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS entries (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id          INTEGER NOT NULL REFERENCES users(id),
	day              TEXT NOT NULL,
	name             TEXT NOT NULL,
	whole_grams      REAL NOT NULL,
	portion          REAL NOT NULL,
	kcal_per_100g    REAL NOT NULL,
	protein_per_100g REAL NOT NULL,
	source           TEXT NOT NULL,
	assumed          TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS entries_by_day ON entries (user_id, day);

-- Body weight, one per day.
CREATE TABLE IF NOT EXISTS weights (
	user_id INTEGER NOT NULL REFERENCES users(id),
	day     TEXT NOT NULL,
	kg      REAL NOT NULL,
	PRIMARY KEY (user_id, day)
);

-- Values read from label photos, one per name.
CREATE TABLE IF NOT EXISTS labels (
	id               INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id          INTEGER NOT NULL REFERENCES users(id),
	name             TEXT NOT NULL,
	name_key         TEXT NOT NULL, -- lowercase; SQLite can't do that for "Солети"
	kcal_per_100g    REAL NOT NULL,
	protein_per_100g REAL NOT NULL,
	UNIQUE (user_id, name_key)
);

-- Saved messages, so a redelivered one is not counted twice.
CREATE TABLE IF NOT EXISTS processed (
	chat_id    INTEGER NOT NULL,
	message_id INTEGER NOT NULL,
	PRIMARY KEY (chat_id, message_id)
);

-- Which entries a chat message talks about, so replies can target them.
CREATE TABLE IF NOT EXISTS message_entries (
	chat_id    INTEGER NOT NULL,
	message_id INTEGER NOT NULL,
	entry_id   INTEGER NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
	PRIMARY KEY (chat_id, message_id, entry_id)
);

-- At most one open question per user.
CREATE TABLE IF NOT EXISTS pending (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL UNIQUE REFERENCES users(id),
	day     TEXT NOT NULL,
	text    TEXT NOT NULL,
	changes TEXT NOT NULL
);`

type Store struct{ db *sql.DB }

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}

	// One connection serializes writers, so SQLite never reports "locked".
	db.SetMaxOpenConns(1)

	s := &Store{db: db}
	err = s.inTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
		return migrate(tx)
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("prepare database: %w", err), db.Close())
	}

	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// UseBot forgets message IDs that belong to another bot.
//
// Every bot numbers its messages from 1. With a copied database, new messages
// would look like ones that were already saved.
func (s *Store) UseBot(ctx context.Context, botID int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var known int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM bot`).Scan(&known)
		if err == nil && known == botID {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// Files from before this table existed belong to the current bot.
		statements := []string{`DELETE FROM bot`}
		if known != 0 {
			statements = append(statements, `DELETE FROM processed`, `DELETE FROM message_entries`)
		}
		for _, stmt := range statements {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}

		_, err = tx.ExecContext(ctx, `INSERT INTO bot (id) VALUES (?)`, botID)
		return err
	})
}

// User returns the user, creating it with default targets on first contact.
func (s *Store) User(ctx context.Context, id int64, timezone string) (food.User, error) {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (id, kcal_target, protein_target, timezone) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		id, food.DefaultKcalTarget, food.DefaultProteinTarget, timezone)
	if err != nil {
		return food.User{}, err
	}

	u := food.User{ID: id}
	err = s.db.QueryRowContext(ctx, `SELECT kcal_target, protein_target, timezone FROM users WHERE id = ?`, id).
		Scan(&u.Targets.Kcal, &u.Targets.Protein, &u.Timezone)

	return u, err
}

func (s *Store) SetTimezone(ctx context.Context, userID int64, timezone string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET timezone = ? WHERE id = ?`, timezone, userID)
	return err
}

func (s *Store) SetTargets(ctx context.Context, userID int64, t food.Targets) error {
	return setTargets(ctx, s.db, userID, t)
}

// SetWeight saves the weight of a day. The last one wins.
func (s *Store) SetWeight(ctx context.Context, userID int64, w food.Weight) error {
	return setWeight(ctx, s.db, userID, w)
}

// Weights returns the user's weights since a day, oldest first.
func (s *Store) Weights(ctx context.Context, userID int64, since string) ([]food.Weight, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT day, kg FROM weights WHERE user_id = ? AND day >= ? ORDER BY day`, userID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var weights []food.Weight
	for rows.Next() {
		var w food.Weight
		if err := rows.Scan(&w.Day, &w.Kg); err != nil {
			return nil, err
		}
		weights = append(weights, w)
	}

	return weights, rows.Err()
}

// KcalByDay returns what was eaten on each day since a day. Days without food are missing.
func (s *Store) KcalByDay(ctx context.Context, userID int64, since string) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT day, whole_grams, portion, kcal_per_100g FROM entries WHERE user_id = ? AND day >= ?`, userID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	kcal := map[string]float64{}
	for rows.Next() {
		var day string
		var e food.Entry
		if err := rows.Scan(&day, &e.WholeGrams, &e.Portion, &e.KcalPer100g); err != nil {
			return nil, err
		}
		kcal[day] += e.Kcal()
	}

	return kcal, rows.Err()
}

// Entries returns the user's entries for a day, oldest first.
func (s *Store) Entries(ctx context.Context, userID int64, day string) ([]food.Entry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, whole_grams, portion, kcal_per_100g, protein_per_100g, source, assumed
		FROM entries WHERE user_id = ? AND day = ? ORDER BY id`, userID, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []food.Entry
	for rows.Next() {
		var e food.Entry
		if err := rows.Scan(&e.ID, &e.Name, &e.WholeGrams, &e.Portion, &e.KcalPer100g, &e.ProteinPer100g, &e.Source, &e.Assumed); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}

	return entries, rows.Err()
}

// Labels returns the foods whose label the user photographed, oldest first.
func (s *Store) Labels(ctx context.Context, userID int64) ([]food.Saved, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, kcal_per_100g, protein_per_100g FROM labels WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var labels []food.Saved
	for rows.Next() {
		var l food.Saved
		if err := rows.Scan(&l.ID, &l.Name, &l.KcalPer100g, &l.ProteinPer100g); err != nil {
			return nil, err
		}
		labels = append(labels, l)
	}

	return labels, rows.Err()
}

// Processed reports whether the message was already saved.
func (s *Store) Processed(ctx context.Context, ref food.MessageRef) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM processed WHERE chat_id = ? AND message_id = ?)`,
		ref.ChatID, ref.MessageID).Scan(&found)

	return found, err
}

// Linked returns the IDs of the user's entries that a message talks about.
func (s *Store) Linked(ctx context.Context, userID int64, ref food.MessageRef) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT e.id FROM message_entries m JOIN entries e ON e.id = m.entry_id
		WHERE m.chat_id = ? AND m.message_id = ? AND e.user_id = ? ORDER BY e.id`, ref.ChatID, ref.MessageID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}

	return ids, rows.Err()
}

// Link remembers that a message talks about these entries.
func (s *Store) Link(ctx context.Context, ref food.MessageRef, entryIDs []int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return link(ctx, tx, ref, entryIDs) })
}

// Pending returns the open question of that day, or nil.
func (s *Store) Pending(ctx context.Context, userID int64, day string) (*food.Pending, error) {
	var p food.Pending
	var changes string

	err := s.db.QueryRowContext(ctx, `SELECT id, text, changes FROM pending WHERE user_id = ? AND day = ?`, userID, day).
		Scan(&p.ID, &p.Text, &changes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if err := json.Unmarshal([]byte(changes), &p.Changes); err != nil {
		return nil, fmt.Errorf("decode pending %d: %w", p.ID, err)
	}

	return &p, nil
}

// Commit is everything one message changes.
type Commit struct {
	UserID  int64
	Day     string
	Message food.MessageRef

	Added   []food.Entry
	Edited  []food.Entry
	Deleted []int64
	Learned []food.Saved // labels to remember; an existing name is overwritten
	Forgot  []int64      // label IDs
	Targets *food.Targets
	WeighIn *food.Weight
	Pending *food.Pending // the new open question, if any
}

// Save applies a commit completely or not at all.
// It fills in the IDs of c.Added.
func (s *Store) Save(ctx context.Context, c *Commit) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := claim(ctx, tx, c.Message); err != nil {
			return err
		}

		if err := saveEntries(ctx, tx, c); err != nil {
			return err
		}

		if err := saveLabels(ctx, tx, c); err != nil {
			return err
		}

		if c.Targets != nil {
			if err := setTargets(ctx, tx, c.UserID, *c.Targets); err != nil {
				return err
			}
		}

		if c.WeighIn != nil {
			if err := setWeight(ctx, tx, c.UserID, *c.WeighIn); err != nil {
				return err
			}
		}

		return savePending(ctx, tx, c)
	})
}

// claim makes sure a message only takes effect once.
func claim(ctx context.Context, tx *sql.Tx, ref food.MessageRef) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO processed (chat_id, message_id) VALUES (?, ?) ON CONFLICT DO NOTHING`,
		ref.ChatID, ref.MessageID)
	if err != nil {
		return err
	}

	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrProcessed
	}

	return nil
}

func saveEntries(ctx context.Context, tx *sql.Tx, c *Commit) error {
	var touched []int64

	for i := range c.Added {
		e := &c.Added[i]
		res, err := tx.ExecContext(ctx, `
			INSERT INTO entries (user_id, day, name, whole_grams, portion, kcal_per_100g, protein_per_100g, source, assumed)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.UserID, c.Day, e.Name, e.WholeGrams, e.Portion, e.KcalPer100g, e.ProteinPer100g, e.Source, e.Assumed)
		if err != nil {
			return err
		}
		if e.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		touched = append(touched, e.ID)
	}

	for _, e := range c.Edited {
		_, err := tx.ExecContext(ctx, `
			UPDATE entries SET name = ?, whole_grams = ?, portion = ?, kcal_per_100g = ?, protein_per_100g = ?, source = ?, assumed = ?
			WHERE id = ? AND user_id = ?`,
			e.Name, e.WholeGrams, e.Portion, e.KcalPer100g, e.ProteinPer100g, e.Source, e.Assumed, e.ID, c.UserID)
		if err != nil {
			return err
		}
		touched = append(touched, e.ID)
	}

	for _, id := range c.Deleted {
		if _, err := tx.ExecContext(ctx, `DELETE FROM entries WHERE id = ? AND user_id = ?`, id, c.UserID); err != nil {
			return err
		}
	}

	return link(ctx, tx, c.Message, touched)
}

func saveLabels(ctx context.Context, tx *sql.Tx, c *Commit) error {
	for _, id := range c.Forgot {
		if _, err := tx.ExecContext(ctx, `DELETE FROM labels WHERE id = ? AND user_id = ?`, id, c.UserID); err != nil {
			return err
		}
	}

	for _, l := range c.Learned {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO labels (user_id, name, name_key, kcal_per_100g, protein_per_100g) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (user_id, name_key) DO UPDATE SET
				name = excluded.name, kcal_per_100g = excluded.kcal_per_100g, protein_per_100g = excluded.protein_per_100g`,
			c.UserID, l.Name, nameKey(l.Name), l.KcalPer100g, l.ProteinPer100g)
		if err != nil {
			return err
		}
	}

	return nil
}

// nameKey makes "Солети" and "СОЛЕТИ" the same label.
func nameKey(name string) string { return strings.ToLower(name) }

// savePending replaces the user's open question with the new one, if any.
func savePending(ctx context.Context, tx *sql.Tx, c *Commit) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM pending WHERE user_id = ?`, c.UserID); err != nil {
		return err
	}
	if c.Pending == nil {
		return nil
	}

	changes, err := json.Marshal(c.Pending.Changes)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO pending (user_id, day, text, changes) VALUES (?, ?, ?, ?)`,
		c.UserID, c.Day, c.Pending.Text, string(changes))
	return err
}

func link(ctx context.Context, tx *sql.Tx, ref food.MessageRef, entryIDs []int64) error {
	for _, id := range entryIDs {
		_, err := tx.ExecContext(ctx, `INSERT INTO message_entries (chat_id, message_id, entry_id) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`,
			ref.ChatID, ref.MessageID, id)
		if err != nil {
			return err
		}
	}

	return nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func setTargets(ctx context.Context, db execer, userID int64, t food.Targets) error {
	_, err := db.ExecContext(ctx, `UPDATE users SET kcal_target = ?, protein_target = ? WHERE id = ?`, t.Kcal, t.Protein, userID)
	return err
}

func setWeight(ctx context.Context, db execer, userID int64, w food.Weight) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO weights (user_id, day, kg) VALUES (?, ?, ?) ON CONFLICT (user_id, day) DO UPDATE SET kg = excluded.kg`,
		userID, w.Day, w.Kg)
	return err
}

func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}

	return tx.Commit()
}
