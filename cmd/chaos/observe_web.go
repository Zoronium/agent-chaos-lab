package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"agentchaoslab/internal/explorer"
)

func startReplayDashboard() (string, func(observation), func(), error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, nil, err
	}
	host := listener.Addr().String()
	journal := &dashboardJournal{updated: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = explorer.Render(w, []byte(`{"live":true}`))
	})
	mux.HandleFunc("GET /events", journal.stream)
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != host {
				http.Error(w, "Unknown host", http.StatusForbidden)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			mux.ServeHTTP(w, r)
		}),
	}
	go server.Serve(listener)
	return "http://" + host, journal.append, func() { _ = server.Close() }, nil
}

type dashboardJournal struct {
	mu      sync.Mutex
	entries []observation
	updated chan struct{}
}

func (journal *dashboardJournal) append(event observation) {
	journal.mu.Lock()
	defer journal.mu.Unlock()
	journal.entries = append(journal.entries, event)
	close(journal.updated)
	journal.updated = make(chan struct{})
}

func (journal *dashboardJournal) read(offset int) ([]observation, <-chan struct{}) {
	journal.mu.Lock()
	defer journal.mu.Unlock()
	return slices.Clone(journal.entries[min(offset, len(journal.entries)):]), journal.updated
}

func (journal *dashboardJournal) stream(w http.ResponseWriter, r *http.Request) {
	cursor, _ := strconv.Atoi(r.Header.Get("Last-Event-ID"))
	cursor = max(0, cursor)
	keepalive := time.NewTicker(10 * time.Second)
	defer keepalive.Stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	response := http.NewResponseController(w)
	setDeadline := func() {
		_ = response.SetWriteDeadline(time.Now().Add(3 * time.Second))
	}
	setDeadline()
	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil || response.Flush() != nil {
		return
	}
	for {
		entries, updated := journal.read(cursor)
		for _, event := range entries {
			data, err := json.Marshal(event)
			if err != nil {
				return
			}
			cursor++
			setDeadline()
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", cursor, data); err != nil {
				return
			}
		}
		if len(entries) != 0 && response.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-updated:
		case <-keepalive.C:
			setDeadline()
			if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil || response.Flush() != nil {
				return
			}
		}
	}
}
