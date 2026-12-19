package main

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

func (a *App) correctionState() map[string]any {
	mode := a.cfg.Correction.effective().Mode
	rows, err := a.store.corrections()
	if err != nil {
		return map[string]any{"mode": mode, "error": "读取纠偏记录失败"}
	}
	views := make([]map[string]any, 0, len(rows))
	for _, c := range rows {
		views = append(views, map[string]any{"id": c.ID, "domain": c.Fault.Domain, "source": c.Fault.Source, "network": c.Fault.Network, "port": c.Fault.Port, "route": c.Fault.Route, "state": c.State, "reason": correctionReason(c.Reason), "reasonCode": c.Reason, "decision": c.Decision, "updated": c.Updated, "next": c.Next, "appliedAt": c.AppliedAt, "observedAt": c.ObservedAt, "receipt": c.Receipt, "rollbackReceipt": c.RollbackReceipt, "evidence": c.Evidence, "verification": c.Verification, "verificationAttempts": c.VerificationAttempts})
	}
	h, _ := diagnose(a.store.db, mode, time.Now())
	entries, logErr := a.store.traces()
	protected := append(append([]string{}, fixedServices...), a.cfg.Correction.ProtectedSuffixes...)
	return map[string]any{"health": h, "lastMessage": correctionReason(h.LastReason), "traces": entries, "traceError": logErr != nil, "protected": protected, "controls": a.cfg.Correction.Controls, "routerDNS": a.cfg.Correction.RouterDNS, "mode": mode, "paused": a.store.correctionPaused(), "cases": views, "dailyProbeLimit": correctionDailyProbes, "dailyChangeLimit": correctionDailyChanges, "confirmDelaySeconds": correctionConfirmDelay, "verificationLimit": correctionVerificationLimit, "rulesConfigured": a.cfg.Correction.RulesURL != ""}
}

func (a *App) correctionLoop(ctx context.Context) {
	var timer *time.Timer
	var due <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-a.autoWake:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
			timer = nil
			due = nil
		}
		if !a.reserveProbe(time.Now(), 0) {
			continue
		}
		_, err := a.correction.Step(ctx)
		a.mu.Lock()
		a.probing = false
		a.probeDomain = ""
		a.mu.Unlock()
		// Do not wake this loop from its own status update.
		a.mu.Lock()
		if err != nil {
			a.states["correction"] = Health{false, "纠偏状态保存失败，未继续发布"}
		} else {
			a.states["correction"] = Health{true, ""}
		}
		a.mu.Unlock()
		a.publish()
		// A single timer serves persisted due work. There is no new router or
		// cloud polling loop; new faults arrive through the existing streams.
		next := a.store.nextCorrection()
		if next > 0 {
			delay := time.Until(time.Unix(next, 0))
			if delay < time.Second {
				delay = time.Second
			}
			timer = time.NewTimer(delay)
			due = timer.C
		}
	}
}

func (a *App) manualCorrectionProbe(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Domain, ID, State string
		Next              int64
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&input) != nil || input.Domain == "" || domainName(input.Domain) != input.Domain || input.ID == "" {
		fail(w, 400, "无效的纠偏记录")
		return
	}
	if a.correction == nil || !a.reserveProbe(time.Now(), 0) {
		fail(w, 409, "纠偏未开启、采集不可用或已有复测")
		return
	}
	defer a.releaseProbe()
	if err := a.correction.manualRound(r.Context(), input.Domain, input.ID, input.State, input.Next); err != nil {
		fail(w, 409, "本轮未执行或未完成，请刷新查看状态")
		return
	}
	reply(w, map[string]bool{"ok": true})
}
