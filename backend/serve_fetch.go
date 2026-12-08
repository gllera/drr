package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"drr/engine"
	"drr/internal/jsonx"
)

// handleFetch runs one fetch cycle over every feed in parallel and streams
// per-feed progress as SSE — the same all-feeds cycle as `drr fetch`. A
// feed's fetch runs without the store's write lock; only the short write
// sessions take it, each feed's own as it finishes and the cycle end's (D75),
// so a feed's event is sent once the feed is committed. One cycle runs at a
// time in the process (D104): a request made while another runs gets an
// `event: waiting` first, and its cycle starts when that one ends. When the
// cycle fails (an unknown or excluded ?id=, D45; a feed's session or the
// cycle end's, the lock taken past the busy timeout among them) the stream
// carries an in-band `event: error` (SSE has already sent 200, so none of
// these can be a 4xx here), whose message is cycleErrMsg's. A cycle that ends
// well sends `done`, naming in skipped the feeds it did not fetch because they
// run #ai and the process runs no #ai step: it has no ai-key-file, or a
// configuration error stopped its engine (D140, the AI-transforms design §5.5).
func handleFetch(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, r, fmt.Errorf("streaming unsupported"))
		return
	}

	// Optional ?id= restricts the cycle to those feeds (the GUI's per-row
	// fetch). Malformed ids are rejected here, before the SSE 200; an unknown
	// id surfaces in-band below, like lock contention.
	var only []int
	for _, s := range r.URL.Query()["id"] {
		id, err := parseFeedID(s)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		only = append(only, id)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Every frame goes through this channel, so only this goroutine writes to
	// w. The request's context bounds only the wait for a running cycle: the
	// cycle itself outlives a client that leaves (onDemandCycle).
	frames := make(chan sseFrame, 64)
	type cycleEnd struct {
		skipped fetchSkips
		err     error
	}
	done := make(chan cycleEnd, 1)
	go func() {
		skipped, err := onDemandCycle(r.Context(), only, func() {
			frames <- sseFrame{"waiting", map[string]string{"status": "waiting"}}
		}, func(p feedProgress) {
			frames <- sseFrame{"feed", p}
		})
		done <- cycleEnd{skipped, err}
		close(frames)
	}()

	for f := range frames {
		writeSSE(w, flusher, f.event, f.data)
	}
	end := <-done
	if end.err != nil {
		writeSSE(w, flusher, "error", map[string]string{"error": cycleErrMsg(end.err)})
		return
	}
	writeSSE(w, flusher, "done", fetchDone{Status: "ok", Skipped: end.skipped.AI})
}

// fetchDone is the fetch stream's `done` frame. It names no skipped #digest
// feed: the stream runs inside drr serve, which fetches them (D159);
// MCP drr_fetch in another process reports those.
type fetchDone struct {
	Status  string `json:"status"`
	Skipped []int  `json:"skipped,omitempty"`
}

// cycleErrMsg is the fetch stream's error message: the cycle's whole error,
// its joined parts on one line. With per-feed sessions (D75) that error may be
// one feed's failed session among committed others, or the cycle end's, so
// contention puts the 409 contract's hint (msgLockContention) in front and
// never in place of what failed: the feed events already sent stand.
func cycleErrMsg(err error) string {
	busy, rest := presentFetchErr(err)
	rest = strings.ReplaceAll(rest, "\n", "; ")
	switch {
	case !busy:
		return rest
	case rest == "":
		return msgLockContention
	}
	return msgLockContention + " (" + rest + ")"
}

// presentFetchErr splits a cycle's error for presentation: whether any part
// is lock contention (engine.ErrBusy, whose raw text wraps os.ErrExist and
// reads as a leak), and the text of the parts that are not, joined by "\n".
// Each handler puts its own hint for the first in front of the second.
func presentFetchErr(err error) (busy bool, rest string) {
	if err == nil {
		return false, ""
	}
	var keep []string
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if j, ok := e.(interface{ Unwrap() []error }); ok {
			for _, c := range j.Unwrap() {
				walk(c)
			}
			return
		}
		if errors.Is(e, engine.ErrBusy) {
			busy = true
			return
		}
		keep = append(keep, e.Error())
	}
	walk(err)
	return busy, strings.Join(keep, "\n")
}

// sseFrame is one frame of the fetch stream: its event name and its data.
type sseFrame struct {
	event string
	data  any
}

func writeSSE(w http.ResponseWriter, f http.Flusher, event string, v any) {
	data, _ := jsonx.Marshal(v)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	f.Flush()
}
