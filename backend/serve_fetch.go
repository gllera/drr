package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
)

// handleFetch runs one fetch cycle over every feed in parallel and streams
// per-feed progress as SSE — the same all-feeds cycle as `drr fetch`. The
// fan-out runs without the store's write lock; only the short write phase
// takes it. When that lock stays taken past the busy timeout, or the cycle
// fails (an unknown or excluded ?id=, D45), the stream carries an in-band
// `event: error` (SSE has already sent 200, so neither can be a 4xx here).
func handleFetch(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, fmt.Errorf("streaming unsupported"))
		return
	}

	// Optional ?id= restricts the cycle to those feeds (the GUI's per-row
	// fetch). Malformed ids are rejected here, before the SSE 200; an unknown
	// id surfaces in-band below, like lock contention.
	var only []int
	for _, s := range r.URL.Query()["id"] {
		id, err := strconv.Atoi(s)
		if err != nil {
			writeErr(w, fmt.Errorf("invalid feed id %q: %w", s, err))
			return
		}
		only = append(only, id)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	progress := make(chan feedProgress, 64)
	done := make(chan error, 1)
	go func() {
		done <- runOnDemandCycle(r.Context(), only, func(p feedProgress) {
			progress <- p
		})
		close(progress)
	}()

	for p := range progress {
		writeSSE(w, flusher, "feed", p)
	}
	if err := <-done; err != nil {
		msg := err.Error()
		if errors.Is(err, os.ErrExist) {
			msg = msgLockContention
		}
		writeSSE(w, flusher, "error", map[string]string{"error": msg})
		return
	}
	writeSSE(w, flusher, "done", map[string]string{"status": "ok"})
}

func writeSSE(w http.ResponseWriter, f http.Flusher, event string, v any) {
	data, _ := json.Marshal(v)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	f.Flush()
}
