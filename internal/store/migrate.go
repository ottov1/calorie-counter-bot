package store

import (
	"database/sql"
	"fmt"

	"calcnt/internal/food"
)

// migrations bring older files up to date, one after the other. The file counts
// how many it has had. Never change or reorder them, only append.
var migrations = []func(*sql.Tx) error{
	moveLabels,
}

// migrate runs the missing migrations, all or nothing.
func migrate(tx *sql.Tx) error {
	var done int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&done); err != nil {
		return err
	}

	for i := done; i < len(migrations); i++ {
		if err := migrations[i](tx); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	if done >= len(migrations) {
		return nil
	}

	_, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)))
	return err
}

// moveLabels copies labels out of entries, where they used to live. The newest
// one of a name wins. IDs stay the same, because open questions refer to them.
func moveLabels(tx *sql.Tx) error {
	rows, err := tx.Query(`
		SELECT id, user_id, name, kcal_per_100g, protein_per_100g FROM entries
		WHERE source = ? AND name <> ? ORDER BY id DESC`, food.SourceLabel, food.Unnamed)
	if err != nil {
		return err
	}
	defer rows.Close()

	type owned struct {
		food.Saved
		user int64
	}
	var labels []owned

	for rows.Next() {
		var l owned
		if err := rows.Scan(&l.ID, &l.user, &l.Name, &l.KcalPer100g, &l.ProteinPer100g); err != nil {
			return err
		}
		labels = append(labels, l)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, l := range labels {
		_, err := tx.Exec(`
			INSERT INTO labels (id, user_id, name, name_key, kcal_per_100g, protein_per_100g)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			l.ID, l.user, l.Name, nameKey(l.Name), l.KcalPer100g, l.ProteinPer100g)
		if err != nil {
			return err
		}
	}

	return nil
}
