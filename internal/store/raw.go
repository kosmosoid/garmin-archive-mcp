package store

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"time"
)

// ErrInvalidBody means a 2xx response body is not valid JSON (for example a
// truncated download). It is a problem of that one key, not of the database.
var ErrInvalidBody = errors.New("body is not valid JSON")

// RawRow is the latest non-empty stored body for one key.
type RawRow struct {
	Key       string
	Body      []byte
	FetchedAt time.Time
}

// normalize returns the trimmed body to store and hash. Bodies of non-2xx
// responses and JSON bodies that are [], {}, null or empty are "empty": the
// returned body is nil (stored as NULL, hashed as the empty string).
func normalize(status int, body []byte) ([]byte, error) {
	if status < 200 || status > 299 {
		return nil, nil
	}
	b := bytes.TrimSpace(body)
	switch string(b) {
	case "", "[]", "{}", "null":
		return nil, nil
	}
	if !json.Valid(b) {
		return nil, ErrInvalidBody
	}
	return b, nil
}

// PutRaw appends a new version of (endpoint, key) unless the normalized body
// hash equals the latest stored version. Earlier versions are never modified.
func (d *DB) PutRaw(endpoint, key string, status int, body []byte, at time.Time) (changed bool, err error) {
	nb, err := normalize(status, body)
	if err != nil {
		return false, fmt.Errorf("%s/%s: %w", endpoint, key, err)
	}
	sum := sha256.Sum256(nb)
	hash := hex.EncodeToString(sum[:])

	tx, err := d.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var last string
	err = tx.QueryRow(`SELECT body_sha256 FROM raw_versions WHERE endpoint=? AND key=? ORDER BY fetched_at DESC LIMIT 1`,
		endpoint, key).Scan(&last)
	if err == nil && last == hash {
		return false, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	var bj any
	if nb != nil {
		bj = string(nb)
	}
	if _, err := tx.Exec(`INSERT INTO raw_versions(endpoint, key, fetched_at, http_status, body_json, body_sha256) VALUES(?,?,?,?,?,?)`,
		endpoint, key, fmtTime(at), status, bj, hash); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// Has reports whether any version (including an empty one) exists for the key.
func (d *DB) Has(endpoint, key string) (bool, error) {
	var one int
	err := d.QueryRow(`SELECT 1 FROM raw_versions WHERE endpoint=? AND key=? LIMIT 1`, endpoint, key).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// LatestRaw iterates the latest non-empty version of every key of endpoint, ordered by key.
func (d *DB) LatestRaw(endpoint string) iter.Seq2[RawRow, error] {
	return func(yield func(RawRow, error) bool) {
		rows, err := d.Query(`SELECT key, body_json, fetched_at FROM raw_latest_nonempty WHERE endpoint=? ORDER BY key`, endpoint)
		if err != nil {
			yield(RawRow{}, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var r RawRow
			var body, at string
			if err := rows.Scan(&r.Key, &body, &at); err != nil {
				yield(RawRow{}, err)
				return
			}
			r.Body = []byte(body)
			if r.FetchedAt, err = parseTime(at); err != nil {
				yield(RawRow{}, err)
				return
			}
			if !yield(r, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(RawRow{}, err)
		}
	}
}
