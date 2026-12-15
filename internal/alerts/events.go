package alerts

import (
	"fmt"
	"sort"
	"strings"
)

const (
	budgetRetentionMS = int64(40 * 86400000)
	redactSilenceMS   = int64(60000)
)

func (s *Service) rulesFor(event string) []Rule {
	out := []Rule{}
	for _, r := range s.rulesCached() {
		if r.Enabled && r.Event == event {
			out = append(out, r)
		}
	}
	return out
}

func ruleThreshold(r Rule, def float64) float64 {
	if r.Threshold != nil {
		return *r.Threshold
	}
	return def
}

func (s *Service) firedBefore(key string, silence int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.fired[key]
	if !ok {
		return false
	}
	if at < s.now()-silence {
		delete(s.fired, key)
		return false
	}
	return true
}

func (s *Service) markFired(key string) {
	s.mu.Lock()
	s.fired[key] = s.now()
	s.mu.Unlock()
}

func scopeKey(scope map[string]any) string {
	keys := make([]string, 0, len(scope))
	for k := range scope {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, scope[k]))
	}
	return strings.Join(parts, ",")
}

// Budget reports the period spend of one scope (lg_alert:budget/4). Each rule
// fires once per period when the used ratio reaches its threshold.
func (s *Service) Budget(scope map[string]any, period string, spent, max float64, resetsAt int64) {
	if max <= 0 || !s.HasRules("budget") {
		return
	}
	pct := spent / max * 100
	key := scopeKey(scope)
	for _, r := range s.rulesFor("budget") {
		threshold := ruleThreshold(r, 80)
		if pct < threshold {
			continue
		}
		dedupe := fmt.Sprintf("budget|%s|%s|%d|%s", key, period, resetsAt, r.ID)
		if s.firedBefore(dedupe, budgetRetentionMS) {
			continue
		}
		s.markFired(dedupe)
		level := "warning"
		if pct >= 100 {
			level = "critical"
		}
		s.Notify("budget", level, "Budget threshold reached",
			fmt.Sprintf("Budget for %s has spent %.2f of %.2f (%.1f%%) in the current %s period",
				key, spent, max, pct, period),
			map[string]any{"scope": scope, "period": period, "spent_usd": spent,
				"max_usd": max, "used_pct": pct})
	}
}

// PlanStatus reports one credential's quota windows (lg_alert:plan_status/3).
// Each rule fires once per window period and sends a recovery notice after the
// window resets below the threshold.
func (s *Service) PlanStatus(credID, name string, windows []map[string]any) {
	rules := s.rulesFor("plan_quota")
	if len(rules) == 0 {
		return
	}
	for _, w := range windows {
		window, _ := w["name"].(string)
		used, _ := toFloat(w["used_pct"])
		resets, _ := toFloat(w["resets_at"])
		for _, r := range rules {
			threshold := ruleThreshold(r, 90)
			recoverKey := credID + "|" + window + "|" + r.ID
			if used < threshold {
				s.mu.Lock()
				pending := s.plan[recoverKey]
				delete(s.plan, recoverKey)
				s.mu.Unlock()
				if pending {
					s.Notify("plan_quota", "info", "Plan quota recovered",
						fmt.Sprintf("Plan %s window %s is back below %.0f%% used", name, window, threshold),
						map[string]any{"credential": credID, "window": window})
				}
				continue
			}
			dedupe := fmt.Sprintf("plan|%s|%s|%.0f|%s", credID, window, resets, r.ID)
			if s.firedBefore(dedupe, budgetRetentionMS) {
				s.mu.Lock()
				s.plan[recoverKey] = true
				s.mu.Unlock()
				continue
			}
			s.markFired(dedupe)
			s.mu.Lock()
			s.plan[recoverKey] = true
			s.mu.Unlock()
			level := "warning"
			if used >= 100 {
				level = "critical"
			}
			s.Notify("plan_quota", level, "Plan quota threshold reached",
				fmt.Sprintf("Plan %s window %s has used %.1f%% of its quota", name, window, used),
				map[string]any{"credential": credID, "window": window, "used_pct": used,
					"resets_at": w["resets_at"]})
		}
	}
}

// BalanceStatus reports one credential's prepaid balance (lg_alert:balance_status/3).
func (s *Service) BalanceStatus(credID, name string, amount float64, currency string, alertBelow float64) {
	rules := s.rulesFor("balance_low")
	if len(rules) == 0 {
		return
	}
	for _, r := range rules {
		key := credID + "|" + r.ID
		if amount < alertBelow {
			s.mu.Lock()
			seen := s.low[key]
			s.low[key] = true
			s.mu.Unlock()
			if seen {
				continue
			}
			level := "warning"
			if amount <= 0 {
				level = "critical"
			}
			s.Notify("balance_low", level, "Account balance is low",
				fmt.Sprintf("%s balance is %.2f %s (alert below %.2f)", name, amount, currency, alertBelow),
				map[string]any{"credential": credID, "amount": amount, "currency": currency,
					"alert_below": alertBelow})
			continue
		}
		s.mu.Lock()
		recovered := s.low[key]
		delete(s.low, key)
		s.mu.Unlock()
		if recovered {
			s.Notify("balance_low", "info", "Account balance recovered",
				fmt.Sprintf("%s balance is %.2f %s", name, amount, currency),
				map[string]any{"credential": credID, "amount": amount, "currency": currency})
		}
	}
}

// LoginFailure reports a console login failure that has entered cooldown
// (lg_login_guard → lg_alert:login_brute_force/3).
func (s *Service) LoginFailure(username, peer string, failures int) {
	if !s.HasRules("login_brute_force") {
		return
	}
	s.Notify("login_brute_force", "warning", "Console login brute force detected",
		fmt.Sprintf("%d failed logins for %s from %s", failures, username, peer),
		map[string]any{"username": username, "peer": peer, "failures": failures})
}

// CatalogFailed reports a new catalog synchronisation failure
// (lg_alert:check_catalog/1).
func (s *Service) CatalogFailed(message string, at int64, source any) {
	if !s.HasRules("catalog_sync_failed") {
		return
	}
	s.mu.Lock()
	if at <= s.catalogAt {
		s.mu.Unlock()
		return
	}
	s.catalogAt = at
	s.mu.Unlock()
	s.Notify("catalog_sync_failed", "warning", "Catalog sync failed", message,
		map[string]any{"source": source})
}

// RedactFailure reports one failed small-model detection; the engine has no
// model today, so this only fires when the redaction pass panics.
func (s *Service) RedactFailure(kind, action string) {
	rules := s.rulesFor("redact_ner_failed")
	if len(rules) == 0 {
		return
	}
	for _, r := range rules {
		key := "redact|" + r.ID
		if s.firedBefore(key, redactSilenceMS) {
			continue
		}
		s.markFired(key)
		s.Notify("redact_ner_failed", "warning", "Redaction detection failed",
			fmt.Sprintf("Redaction %s failed (%s)", kind, action),
			map[string]any{"kind": kind, "action": action})
	}
}
