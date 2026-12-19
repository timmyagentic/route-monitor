package main

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type widgetActivity struct {
	Connections int64            `json:"connections"`
	Errors      int64            `json:"errors"`
	Sources     int64            `json:"sources"`
	Pending     int64            `json:"pending"`
	Direct      int64            `json:"direct"`
	HongKong    int64            `json:"hongKong"`
	Japan       int64            `json:"japan"`
	Other       int64            `json:"other"`
	LastError   *widgetError     `json:"lastError,omitempty"`
	Correction  widgetCorrection `json:"correction"`
}

type widgetError struct {
	Class string `json:"class"`
	Route string `json:"route"`
	Time  int64  `json:"time"`
}

type widgetCorrection struct {
	Mode      string `json:"mode"`
	Paused    bool   `json:"paused"`
	Active    int64  `json:"active"`
	Attention int64  `json:"attention"`
	Probes    int64  `json:"probes"`
}

func (s *Store) widgetActivity(ctx context.Context, now time.Time, mode string) (widgetActivity, error) {
	var stats widgetActivity
	cutoff := now.Add(-24 * time.Hour).Unix()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE e.kind='connection'),
			COUNT(*) FILTER (WHERE e.kind='error'),
			COUNT(DISTINCT NULLIF(e.source,'')) FILTER (WHERE e.kind='connection'),
			COUNT(DISTINCT NULLIF(e.domain,'')) FILTER (
				WHERE e.kind='error' AND (h.handled_revision IS NULL OR h.handled_revision<>h.error_revision)),
			COUNT(*) FILTER (WHERE e.kind='connection' AND e.route='DIRECT'),
			COUNT(*) FILTER (WHERE e.kind='connection' AND e.route='HK'),
			COUNT(*) FILTER (WHERE e.kind='connection' AND e.route='JP')
		FROM events e LEFT JOIN domain_handling h ON h.domain=e.domain WHERE e.ts>?`, cutoff).Scan(
		&stats.Connections, &stats.Errors, &stats.Sources, &stats.Pending, &stats.Direct, &stats.HongKong, &stats.Japan)
	if err != nil {
		return stats, err
	}
	stats.Other = stats.Connections - stats.Direct - stats.HongKong - stats.Japan

	var recent widgetError
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(error,''),COALESCE(route,''),ts FROM events
		WHERE kind='error' AND ts>? ORDER BY ts DESC,id DESC LIMIT 1`, cutoff).Scan(&recent.Class, &recent.Route, &recent.Time)
	switch {
	case err == nil:
		// Historical records may predate classified warnings. Never return raw text.
		switch recent.Class {
		case "连接超时", "连接被拒绝", "连接被重置", "DNS 解析错误", "TLS 证书错误":
		default:
			recent.Class = "连接失败（未分类）"
		}
		switch recent.Route {
		case "DIRECT", "HK", "JP":
		default:
			recent.Route = "OTHER"
		}
		stats.LastError = &recent
	case !errors.Is(err, sql.ErrNoRows):
		return stats, err
	}

	if mode == "" {
		mode = "off"
	}
	stats.Correction.Mode = mode
	err = tx.QueryRowContext(ctx, `
		SELECT
			COALESCE((SELECT paused FROM correction_settings WHERE id=1),0),
			COUNT(*) FILTER (WHERE next_at>0),
			COUNT(*) FILTER (WHERE state='attention'),
			(SELECT COUNT(*) FROM correction_probes WHERE started>?)
		FROM correction_cases`, cutoff).Scan(
		&stats.Correction.Paused, &stats.Correction.Active, &stats.Correction.Attention, &stats.Correction.Probes)
	if err != nil {
		return stats, err
	}
	return stats, tx.Commit()
}
