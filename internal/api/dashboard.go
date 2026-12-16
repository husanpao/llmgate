package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/husanpao/llmgate/internal/dashboard"
	"golang.org/x/net/websocket"
)

// DashboardWS serves GET /api/dashboard/ws.
func (a *API) DashboardWS(w http.ResponseWriter, r *http.Request) {
	sub, ok := a.dashboardSubscriber(w, r)
	if !ok {
		return
	}
	websocket.Handler(func(ws *websocket.Conn) {
		defer sub.Close()
		defer ws.Close()
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				var msg struct {
					Type string `json:"type"`
				}
				if err := websocket.JSON.Receive(ws, &msg); err != nil {
					return
				}
				if msg.Type == "resync" {
					a.dashboard.Resync(sub)
				}
			}
		}()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-done:
				return
			case frame, open := <-sub.Frames():
				if !open {
					return
				}
				if _, err := ws.Write(frame); err != nil {
					return
				}
			}
		}
	}).ServeHTTP(w, r)
}

// DashboardStream serves GET /api/dashboard/stream (SSE fallback).
func (a *API) DashboardStream(w http.ResponseWriter, r *http.Request) {
	sub, ok := a.dashboardSubscriber(w, r)
	if !ok {
		return
	}
	defer sub.Close()

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case frame, open := <-sub.Frames():
			if !open {
				return
			}
			event := "message"
			var head struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(frame, &head) == nil && head.Type != "" {
				event = head.Type
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, frame); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (a *API) dashboardSubscriber(w http.ResponseWriter, r *http.Request) (*dashboard.Subscriber, bool) {
	if a.dashboard == nil {
		http.Error(w, "dashboard unavailable", http.StatusServiceUnavailable)
		return nil, false
	}
	u, ok := UserFrom(r.Context())
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	role := "user"
	if u.Role == "admin" {
		role = "admin"
	}
	sub, err := a.dashboard.Subscribe(u.ID, role)
	if err != nil {
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return nil, false
	}
	return sub, true
}
