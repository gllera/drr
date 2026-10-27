package mod

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"

	"drr/internal/jsonx"
)

// The recording and replay seams (D176). `drr serve` records what a
// fetch took in from outside; a replay answers the same questions from that
// recording, with no network and no process. Both ride the context, so a
// module needs no new parameter and a fetch that carries neither is unchanged.

// SafeClient is the process's shared SSRF-guarded client, for a caller outside
// this package that wraps its transport (a recorder) and hands the result to
// WithHTTPClient.
func SafeClient() *http.Client { return safeClient() }

type (
	httpClientKey struct{}
	recorderKey   struct{}
	tapeKey       struct{}
)

// WithHTTPClient makes the built-ins that fetch pages (#readability) use c
// instead of their default client. c should keep the SSRF guard by wrapping
// SafeClient().Transport: the URLs it fetches come from feed content.
func WithHTTPClient(ctx context.Context, c *http.Client) context.Context {
	return context.WithValue(ctx, httpClientKey{}, c)
}

// httpClientFrom is the context's client, else def. Under a Tape with no
// client set it is a client that refuses every request (NotRecorded), so a
// replay never makes a network request (D176).
func httpClientFrom(ctx context.Context, def *http.Client) *http.Client {
	if c, _ := ctx.Value(httpClientKey{}).(*http.Client); c != nil {
		return c
	}
	if t := TapeFrom(ctx); t != nil {
		return &http.Client{Transport: refuseTransport{t}}
	}
	return def
}

// Recorder is told what came into a fetch from outside. What is recorded is
// what came in from outside: HTTP bodies (through the client WithHTTPClient
// carries), a shell step's stdout, an ingest command's stdout, and #selfhost's
// outcomes. Media bytes never are, which is why #selfhost reports an outcome
// per URL (the marker, else plan 1's miss reason) and keeps the shared client.
// Stderr, the environment and request headers are never reported. Methods are
// called from the feed worker and must not block it.
type Recorder interface {
	Selfhost(url, marker, miss string)
	Shell(token string, input [32]byte, stdout []byte)
	IngestStdout(stdout []byte)
}

// Tape answers from a recording. A step asks it instead of reaching outside;
// recorded=false means the recording does not hold the answer. Missing reports
// a request or command a step needed and could not have (the item's replay
// ends); Unrecorded reports one that was kept as it came (an unrecorded
// #selfhost URL stays remote).
type Tape interface {
	Selfhost(url string) (marker, miss string, recorded bool)
	Shell(token string, input [32]byte) (stdout []byte, recorded bool)
	IngestStdout() (stdout []byte, recorded bool)
	Missing(what string)
	Unrecorded(what string)
}

// WithRecorder returns ctx carrying r.
func WithRecorder(ctx context.Context, r Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

// RecorderFrom is the context's recorder, nil when unset.
func RecorderFrom(ctx context.Context) Recorder {
	r, _ := ctx.Value(recorderKey{}).(Recorder)
	return r
}

// WithTape returns ctx carrying t.
func WithTape(ctx context.Context, t Tape) context.Context {
	return context.WithValue(ctx, tapeKey{}, t)
}

// TapeFrom is the context's tape, nil when unset.
func TapeFrom(ctx context.Context) Tape {
	t, _ := ctx.Value(tapeKey{}).(Tape)
	return t
}

// encodeStdin is the one encoding of a command's stdin (the item or request as
// JSON, HTML unescaped): RunSubprocessJSON writes it, StdinHash hashes it.
func encodeStdin(v any) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	if err := jsonx.Encode(&buf, v); err != nil {
		return nil, fmt.Errorf("encode stdin: %w", err)
	}
	return &buf, nil
}

// StdinHash is the sha256 of exactly the JSON RunSubprocessJSON writes to a
// command's stdin for v, so a recording and a replay key a shell step by the
// same bytes.
func StdinHash(v any) ([32]byte, error) {
	buf, err := encodeStdin(v)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(buf.Bytes()), nil
}

// NotRecorded is the error ending an item's replay: what the recording does
// not hold. Its text is spelled here once; errors.Is(err, ErrNotRecorded)
// finds it however it is wrapped.
func NotRecorded(what string) error { return fmt.Errorf("%w: %s", ErrNotRecorded, what) }

// ErrNotRecorded is what every NotRecorded error wraps (D176).
var ErrNotRecorded = errors.New("not recorded")

// refuseTransport answers every request with NotRecorded, so a replay can
// never reach the network whatever client a step would have used.
type refuseTransport struct{ tape Tape }

func (t refuseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	what := "request " + r.URL.String()
	t.tape.Missing(what)
	return nil, NotRecorded(what)
}
