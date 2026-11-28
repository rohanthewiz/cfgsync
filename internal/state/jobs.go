package state

import (
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/rohanthewiz/serr"
)

// JobRecord is a finished web-app job (a sync) as stored. Running jobs live
// only in the server's memory; a row is written once, when the job ends, so
// the table never holds a half-finished transcript that looks complete.
type JobRecord struct {
	Key      string // unique; also the job's URL segment
	Kind     string // "sync"
	Started  time.Time
	Finished time.Time
	Status   string // "ok", "failed", "stopped"
	Summary  string // one line
	Output   string // the transcript, as the browser showed it
}

// MaxJobOutput caps a stored transcript. A sync's output is a few KB; the
// cap only matters if something loops, and then the start of the output —
// which says what went wrong first — is the part worth keeping.
const MaxJobOutput = 256 << 10

// SaveJob stores a finished job.
func (s *Store) SaveJob(j JobRecord) error {
	if len(j.Output) > MaxJobOutput {
		j.Output = j.Output[:MaxJobOutput] + "\n… (transcript truncated)"
	}
	err := s.session(func(db *sql.DB) error {
		_, err := db.Exec(`INSERT INTO jobs (key, kind, started, finished, status, summary, output)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			j.Key, j.Kind, j.Started.UTC(), j.Finished.UTC(), j.Status, j.Summary, j.Output)
		return err
	})
	return wrap(err, "could not record job", "key", j.Key)
}

// Jobs lists recent jobs, newest first, without their transcripts (a list
// page has no use for them and they are the bulk of each row).
func (s *Store) Jobs(limit int) ([]JobRecord, error) {
	var out []JobRecord
	err := s.session(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT key, kind, started, finished, status, summary
			FROM jobs ORDER BY started DESC LIMIT $1`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var j JobRecord
			if err := rows.Scan(&j.Key, &j.Kind, &j.Started, &j.Finished, &j.Status, &j.Summary); err != nil {
				return err
			}
			out = append(out, j)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, serr.Wrap(err, "could not read jobs")
	}
	return out, nil
}

// Job returns one job with its transcript, or nil if there is no such key.
func (s *Store) Job(key string) (*JobRecord, error) {
	j := JobRecord{Key: key}
	found := true
	err := s.session(func(db *sql.DB) error {
		err := db.QueryRow(`SELECT kind, started, finished, status, summary, output FROM jobs WHERE key = $1`, key).
			Scan(&j.Kind, &j.Started, &j.Finished, &j.Status, &j.Summary, &j.Output)
		if errors.Is(err, sql.ErrNoRows) {
			found = false
			return nil
		}
		return err
	})
	if err != nil {
		return nil, serr.Wrap(err, "could not read job", "key", key)
	}
	if !found {
		return nil, nil
	}
	return &j, nil
}

// GetInt reads an integer setting, falling back to def when it is unset or
// unparseable — a preference gone bad should not stop the app.
func (s *Store) GetInt(key string, def int) int {
	v, err := s.Get(key)
	if err != nil || v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}
