package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"
)

func recordQuality(dir string, results []observation) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path, err := filepath.Abs(filepath.Join(dir, "quality.db"))
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	file.Close()
	u := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("CREATE TABLE IF NOT EXISTS samples(at INTEGER, sample TEXT); CREATE INDEX IF NOT EXISTS samples_at ON samples(at)"); err != nil {
		return err
	}
	for _, r := range results {
		b, e := json.Marshal(r)
		if e != nil {
			return e
		}
		if _, err = tx.Exec("INSERT INTO samples VALUES(?,?)", r.At, string(b)); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("DELETE FROM samples WHERE at<?", time.Now().Add(-90*24*time.Hour).Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

type pathKey struct{ Location, Exit, Relay, Revision, Host string }
type pathStats struct {
	pathKey
	Attempts, Verified, Timeouts int
	Status                       map[string]int
	Last                         int64
	P50, P95, P99                *int64
	totals                       []int64
}

func qualitySummary(dir string, window time.Duration) ([]*pathStats, error) {
	if window <= 0 || window > 90*24*time.Hour {
		return nil, errors.New("choose a positive window up to 2160h")
	}
	db, e := openReadOnly(filepath.Join(dir, "quality.db"))
	if e != nil {
		return nil, e
	}
	defer db.Close()
	now := time.Now()
	rows, e := db.Query("SELECT sample FROM samples WHERE at BETWEEN ? AND ? ORDER BY at,rowid", now.Add(-window).Unix(), now.Unix())
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	index := map[pathKey]*pathStats{}
	out := []*pathStats{}
	for rows.Next() {
		var b string
		var r observation
		if e = rows.Scan(&b); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(b), &r); e != nil {
			return nil, e
		}
		k := pathKey{r.Location, r.Exit, r.Relay, r.Revision, r.Host}
		if index[k] == nil {
			index[k] = &pathStats{pathKey: k, Status: map[string]int{}}
			out = append(out, index[k])
		}
		s := index[k]
		s.Attempts++
		s.Status[r.Status]++
		s.Last = r.At
		if r.Status == "ok" {
			s.Verified++
			s.totals = append(s.totals, r.Total)
		}
		if r.Status == "timeout" {
			s.Timeouts++
		}
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	for _, s := range out {
		slices.Sort(s.totals)
		if n := s.Verified; n > 0 {
			s.P50 = &s.totals[(n-1)/2]
			if n >= 20 {
				s.P95 = &s.totals[(95*n-1)/100]
			}
			if n >= 100 {
				s.P99 = &s.totals[(99*n-1)/100]
			}
		}
	}
	return out, nil
}
