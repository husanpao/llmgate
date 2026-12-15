package logs

import (
	"encoding/json"

	"github.com/husanpao/llmgate/internal/session"
)

// backfillBatch bounds how many rows one transaction repairs.
const backfillBatch = 500

// BackfillSessions repairs request logs written before the gateway derived
// session identities: every stored chat log without a session gets the derived
// id (from its recorded request) and the matching session summaries, so the
// console session list matches what the reference would have recorded.
func (w *Writer) BackfillSessions() error {
	rows, err := w.db.SQLDB().Query(`SELECT l.id, l.payload, COALESCE(m.body, '')
		FROM request_log l LEFT JOIN log_message m ON m.log_id = l.id
		WHERE instr(l.payload, '"session"') = 0`)
	if err != nil {
		return err
	}
	type pending struct {
		id      string
		payload string
		sid     string
		delta   map[string]any
	}
	batch := make([]pending, 0, backfillBatch)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		tx, err := w.db.SQLDB().Begin()
		if err != nil {
			return err
		}
		deltas := make(map[string]map[string]any, len(batch))
		for _, item := range batch {
			if _, err := tx.Exec(`UPDATE request_log SET payload = ? WHERE id = ?`, item.payload, item.id); err != nil {
				_ = tx.Rollback()
				return err
			}
			if prev, ok := deltas[item.sid]; ok {
				deltas[item.sid] = mergeSession(prev, item.delta)
				continue
			}
			deltas[item.sid] = item.delta
		}
		if err := mergeSessions(tx, deltas); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}

	for rows.Next() {
		var id, payload, body string
		if err := rows.Scan(&id, &payload, &body); err != nil {
			_ = rows.Close()
			return err
		}
		log, delta, ok := backfillSession(payload, body)
		if !ok {
			continue
		}
		encoded, err := marshalJSON(log)
		if err != nil {
			continue
		}
		batch = append(batch, pending{
			id: id, payload: string(encoded),
			sid: log["session"].(string), delta: delta,
		})
		if len(batch) >= backfillBatch {
			if err := flush(); err != nil {
				_ = rows.Close()
				return err
			}
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	return flush()
}

// backfillSession computes the session fields of one stored log. It returns the
// updated document and the session increment, or ok=false when the request
// carries no conversation content.
func backfillSession(payload, body string) (map[string]any, map[string]any, bool) {
	if body == "" {
		return nil, nil, false
	}
	var log map[string]any
	if json.Unmarshal([]byte(payload), &log) != nil {
		return nil, nil, false
	}
	if _, ok := log["session"]; ok {
		return nil, nil, false
	}
	var stored struct {
		Request map[string]any `json:"request"`
	}
	if json.Unmarshal([]byte(body), &stored) != nil || stored.Request == nil {
		return nil, nil, false
	}
	format, _ := log["format"].(string)
	switch format {
	case "openai", "anthropic", "responses":
	default:
		return nil, nil, false
	}
	if _, ok := stored.Request["messages"]; !ok {
		if _, ok := stored.Request["input"]; !ok {
			return nil, nil, false
		}
	}
	keyID, _ := log["key_id"].(string)
	sid, source, ok := session.ID(nil, stored.Request, keyID)
	if !ok {
		return nil, nil, false
	}
	log["session"] = sid
	log["session_source"] = source
	if session.NewTurn(format, stored.Request) {
		log["new_turn"] = true
	}
	return log, sessionDelta(log), true
}
