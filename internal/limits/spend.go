package limits

import (
	"sync"

	"github.com/husanpao/llmgate/internal/store/sqlite"
)

// Spend accumulates USD spend per scope and period in micro-USD. It mirrors
// lg_budget's ETS counters: every request adds its cost to the day, week and
// month buckets of the key, user and tags; the budget configuration period is
// read at check time, so changing it takes effect immediately.
type Spend struct {
	mu    sync.RWMutex
	cents map[spendKey]int64
}

type spendKey struct {
	ScopeType string
	ID        string
	Period    string
	Start     int64
}

// NewSpend returns an empty tracker.
func NewSpend() *Spend { return &Spend{cents: map[spendKey]int64{}} }

// Add records a completed request's cost for every scope it belongs to.
func (s *Spend) Add(now int64, keyID, userID string, keyTags []string, usd float64) {
	if usd <= 0 {
		return
	}
	value := micro(usd)
	s.mu.Lock()
	defer s.mu.Unlock()
	add := func(scopeType, id string) {
		if id == "" {
			return
		}
		for _, period := range []string{"day", "week", "month"} {
			k := spendKey{scopeType, id, period, PeriodStart(period, now)}
			s.cents[k] += value
		}
	}
	add("key", keyID)
	add("user", userID)
	for _, tag := range keyTags {
		add("tag", tag)
	}
}

// Spent returns the USD spent in the current period.
func (s *Spend) Spent(scopeType, id, period string, now int64) float64 {
	return float64(s.SpentMicro(scopeType, id, period, now)) / 1e6
}

// SpentMicro returns the spend in micro-USD.
func (s *Spend) SpentMicro(scopeType, id, period string, now int64) int64 {
	k := spendKey{scopeType, id, period, PeriodStart(period, now)}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cents[k]
}

func (s *Spend) microAt(scopeType, id, period string, start int64) int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cents[spendKey{scopeType, id, period, start}]
}

func (s *Spend) addAt(scopeType, id, period string, start, value int64) {
	if id == "" || value == 0 {
		return
	}
	s.mu.Lock()
	s.cents[spendKey{scopeType, id, period, start}] += value
	s.mu.Unlock()
}

func (s *Spend) sweepBefore(start int64) {
	s.mu.Lock()
	for k := range s.cents {
		if k.Start < start {
			delete(s.cents, k)
		}
	}
	s.mu.Unlock()
}

// Rebuild reloads this week's and this month's spend from the hourly usage
// counters (lg_budget:rebuild/0).
func (s *Spend) Rebuild(db *sqlite.DB) error {
	now := nowMS()
	from := PeriodStart("month", now)
	if week := PeriodStart("week", now); week < from {
		from = week
	}
	rows, err := db.SQLDB().Query(`SELECT hour, 'key', key_id, cost_usd FROM usage_hour
			WHERE hour >= ? AND key_id <> ''
		UNION ALL SELECT hour, 'user', user_id, cost_usd FROM usage_hour
			WHERE hour >= ? AND user_id <> ''
		UNION ALL SELECT hour, 'tag', tag, cost_usd FROM usage_hour
			WHERE hour >= ? AND tag <> ''`, from, from, from)
	if err != nil {
		return err
	}
	defer rows.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	for rows.Next() {
		var (
			hour    int64
			scope   string
			id      string
			costUSD float64
		)
		if err := rows.Scan(&hour, &scope, &id, &costUSD); err != nil {
			return err
		}
		if costUSD == 0 {
			continue
		}
		value := micro(costUSD)
		for _, period := range []string{"day", "week", "month"} {
			start := PeriodStart(period, hour)
			// Only buckets that are still current for that period matter.
			if start == PeriodStart(period, now) {
				s.cents[spendKey{scope, id, period, start}] += value
			}
		}
	}
	return rows.Err()
}
