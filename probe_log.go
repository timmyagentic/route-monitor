package main

import "time"

// Counts describe completed samples and HTTP responses. A failed bridge call
// has unknown traffic; it must not be reported as an unreachable website.
type probeEntry struct {
	Domain    string `json:"domain"`
	Trigger   string `json:"trigger"`
	Started   int64  `json:"started"`
	Stage     string `json:"stage"`
	Reason    string `json:"reason"`
	Samples   int    `json:"samples"`
	Responses int    `json:"responses"`
}

func (s *Store) startTrace(id, domain, trigger string, at int64) error {
	_, err := s.db.Exec("INSERT INTO probe_log(id,domain,origin,started,stage) VALUES(?,?,?,?,'running')", id, domain, trigger, at)
	return err
}
func (s *Store) endTrace(id, stage, reason string, samples, responses int) error {
	_, err := s.db.Exec("UPDATE probe_log SET stage=?,reason=?,samples=?,responses=? WHERE id=?", stage, reason, samples, responses, id)
	return err
}
func (s *Store) traces() ([]probeEntry, error) {
	rows, err := s.db.Query("SELECT domain,origin,started,stage,reason,samples,responses FROM probe_log WHERE started>=? ORDER BY started DESC,rowid DESC LIMIT 50", time.Now().Unix()-7*86400)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []probeEntry{}
	for rows.Next() {
		var x probeEntry
		if err = rows.Scan(&x.Domain, &x.Trigger, &x.Started, &x.Stage, &x.Reason, &x.Samples, &x.Responses); err != nil {
			return nil, err
		}
		if x.Reason != "" {
			x.Reason = correctionReason(x.Reason)
		}
		items = append(items, x)
	}
	return items, rows.Err()
}
