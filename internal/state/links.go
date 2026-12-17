package state

import (
	"database/sql"

	"github.com/rohanthewiz/serr"
)

// The links table is how cfgsync tells its own links apart from anyone
// else's once the manifest no longer says what they are.
//
// While an item is in the manifest, a link at its dst that resolves to its
// src is self-evidently cfgsync's, and apply can repair or remove it. Once
// the item is deleted — on another machine, or by hand — that evidence is
// gone: the link still points into the repo, but nothing says which links
// into the repo cfgsync made and which a person made by hand. Recording
// them here keeps the answer on the machine that has the links:
//
//	apply ─▶ link ~/.foo → <repo>/foo ─▶ record  ~/.foo = foo
//	(item removed from the manifest; the record stays)
//	apply ─▶ ~/.foo is recorded, no item names it, and it still points at
//	         <repo>/foo ─▶ remove the link, forget the record
//
// Rows are keyed by the absolute destination; src is repo-relative, as in
// the manifest, so the record says "the link to this item's file" rather
// than naming an absolute path that a moved checkout would make stale.

// Links returns every recorded link, dst → src. An empty map, not nil, when
// none are recorded.
func (s *Store) Links() (map[string]string, error) {
	out := map[string]string{}
	err := s.session(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT dst, src FROM links`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var dst, src string
			if err := rows.Scan(&dst, &src); err != nil {
				return err
			}
			out[dst] = src
		}
		return rows.Err()
	})
	if err != nil {
		return nil, serr.Wrap(err, "could not read recorded links")
	}
	return out, nil
}

// UpdateLinks records each set entry (dst → src, replacing any earlier src)
// and forgets each dst in forget, in one transaction: a reader never sees
// half an apply's changes.
//
// With nothing to change it returns without opening the database. The file
// is an append-only log and apply runs on every sync, so a run that changed
// no link must not write a record saying so (see TestReadsDoNotGrowTheFile
// for the same rule applied to reads).
func (s *Store) UpdateLinks(set map[string]string, forget []string) error {
	if len(set) == 0 && len(forget) == 0 {
		return nil
	}
	err := s.session(func(db *sql.DB) error {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		// Rollback after a successful Commit is a no-op, so deferring it
		// covers every early return below without a second code path.
		defer func() { _ = tx.Rollback() }()
		for dst, src := range set {
			if _, err := tx.Exec(`INSERT INTO links (dst, src) VALUES ($1, $2)
				ON CONFLICT (dst) DO UPDATE SET src = excluded.src`, dst, src); err != nil {
				return err
			}
		}
		for _, dst := range forget {
			if _, err := tx.Exec(`DELETE FROM links WHERE dst = $1`, dst); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
	return wrap(err, "could not record links")
}
