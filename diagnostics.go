package main

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type correctionHealth struct {
	Mode                string `json:"mode"`
	Paused              bool   `json:"paused"`
	Discovery           string `json:"discovery"`
	Completed           int    `json:"completed7d"`
	Failed              int    `json:"failed7d"`
	LastProbe           int64  `json:"lastProbe"`
	LastReason          string `json:"lastReason,omitempty"`
	PublicationAttempts int    `json:"publicationAttempts7d"`
	Applied             int    `json:"applied7d"`
	Verified            int    `json:"verified7d"`
}

func diagnose(db *sql.DB, mode string, now time.Time) (correctionHealth, error) {
	if mode == "" {
		mode = "off"
	}
	h := correctionHealth{Mode: mode, Discovery: "no_evidence"}
	since := now.Add(-7 * 24 * time.Hour).Unix()
	err := db.QueryRow(`SELECT COALESCE((SELECT paused FROM correction_settings WHERE id=1),0),
 count(*) FILTER(WHERE status='completed'),count(*) FILTER(WHERE status='failed'),COALESCE(max(finished),0),
 COALESCE((SELECT reason FROM correction_history WHERE ts>=?1 ORDER BY ts DESC,id DESC LIMIT 1),''),
 (SELECT count(*) FROM correction_operations WHERE created>=?1 AND rollback=0),
 (SELECT count(*) FROM correction_history WHERE ts>=?1 AND reason='applied'),
 (SELECT count(*) FROM correction_history WHERE ts>=?1 AND reason='watching')
 FROM correction_probes WHERE started>=?1`, since).Scan(&h.Paused, &h.Completed, &h.Failed, &h.LastProbe, &h.LastReason, &h.PublicationAttempts, &h.Applied, &h.Verified)
	if err != nil {
		return correctionHealth{Discovery: "unknown"}, err
	}
	switch {
	case h.Failed > 0 && h.Completed == 0:
		h.Discovery = "failed"
	case h.Failed > 0:
		h.Discovery = "mixed"
	case h.Completed > 0:
		h.Discovery = "completed"
	}
	return h, nil
}
func openReadOnly(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro"}
	return sql.Open("sqlite", u.String())
}
func diagnosticsCLI(dir, mode string) error {
	db, err := openReadOnly(filepath.Join(dir, "history.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	h, err := diagnose(db, mode, time.Now())
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(h)
}
