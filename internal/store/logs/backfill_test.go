package logs

import "testing"

// TestBackfillSessions repairs a stored chat log that predates the gateway's
// session derivation and fills the session summary from it.
func TestBackfillSessions(t *testing.T) {
	w, _ := newWriter(t)
	id := NextID()
	w.Record(entry(id, func(log map[string]any) {
		delete(log, "session")
		log["session_source"] = ""
		delete(log, "session_source")
		delete(log, "new_turn")
	}))
	if err := w.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	before, err := w.Sessions(LogQuery{})
	if err != nil {
		t.Fatalf("sessions before: %v", err)
	}
	if len(before.Items) != 0 {
		t.Fatalf("session rows before backfill = %d", len(before.Items))
	}

	if err := w.BackfillSessions(); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	log, ok, err := w.Log(id)
	if err != nil || !ok {
		t.Fatalf("log: %v %v", ok, err)
	}
	sid, _ := log["session"].(string)
	if len(sid) != 32 || log["session_source"] != "derived" {
		t.Fatalf("backfilled fields: %v", log)
	}

	after, err := w.Sessions(LogQuery{})
	if err != nil {
		t.Fatalf("sessions after: %v", err)
	}
	if len(after.Items) != 1 || after.Items[0]["id"] != sid {
		t.Fatalf("session summaries = %v", after.Items)
	}
	if got := toI64(after.Items[0]["requests"]); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}
