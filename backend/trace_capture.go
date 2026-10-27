package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"drr/aitx"
	"drr/ingest"
	"drr/internal/jsonx"
	"drr/mod"
	"drr/trace"
)

// The capture of a fetch (D176, spec part F §9.1). `drr serve` copies
// what a fetch took in from outside (HTTP exchanges, AI answers, shell steps'
// stdout, #selfhost's outcomes, an ingest command's stdout) and the items it
// made into an in-memory trace.Recording. After the feed's session commits,
// the recording goes to the process's sink, which writes it off the fetch's
// path. A copy of bytes drr already holds: nothing here reads a file, a
// header, an environment or a stderr, and a process with no sink (the CLI,
// MCP, a preview) captures nothing at all.

// traceSink takes a committed fetch's capture. Implementations must not block:
// the feed's worker calls it. stored is the articles the session appended,
// already applied to cap.rec's items (fetchCapture.articles).
type traceSink interface {
	submit(cap *fetchCapture, stored []storedItem)
}

// procTraces is the process's sink: nil in every process but `drr serve`,
// which installs it. Nil means no fetch captures.
var procTraces traceSink

// storedItem is one article a feed's session appended: the dedup GUID hash of
// the item it came from and the id it was given.
type storedItem struct {
	guid uint32
	id   int64
}

// capturedItem is what the capture keeps of an item beyond its ItemRec, in
// memory only: the post-pipe content and the link, which the recording's
// writer needs for the coverage report against the page exchange (spec §9.4)
// and which the recording never stores.
type capturedItem struct {
	idx     int // into fetchCapture.rec.Items
	link    string
	content string // after the pipe, before the asset upload; "" for an item that failed
}

// fetchCapture is one feed's fetch being recorded. It is a mod.Recorder. mu
// guards rec and items: steps call the Recorder from their own goroutines, and
// addInput is shared by the page client and the ingest client. Every access
// goes through a method that takes it; filter is set once at construction.
type fetchCapture struct {
	mu    sync.Mutex
	rec   trace.Recording
	items map[uint32]*capturedItem
}

var _ mod.Recorder = (*fetchCapture)(nil)

func newFetchCapture(c *Feed, eff Recipe, run *fetchRun) *fetchCapture {
	cp := &fetchCapture{
		rec: trace.Recording{
			Feed: c.id, At: run.fetchedAt, Version: version, URL: redactedURL(c.URL),
			Ingest: eff.Ingest, Pipe: slices.Clone(eff.Pipe), Summarize: c.Summarize,
		},
		items: map[uint32]*capturedItem{},
	}
	return cp
}

// redactedURL is raw with any password in its userinfo hidden: the client
// turns that userinfo into an Authorization header, which is never recorded.
// An unparsable URL is not recorded at all.
func redactedURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Redacted()
}

// capturable reports whether a fetch with this ingest is recorded: a #digest
// edition is drr's own ingest, with no outside input to replay.
func capturable(ingestName string) bool {
	return ingestName != ingest.Digest
}

func (cp *fetchCapture) addInput(in trace.Input) {
	cp.mu.Lock()
	cp.rec.Inputs = append(cp.rec.Inputs, in)
	cp.mu.Unlock()
}

// Selfhost records #selfhost's outcome for one media URL: the marker it wrote,
// else the reason it kept the URL. Never the bytes.
func (cp *fetchCapture) Selfhost(url, marker, miss string) {
	meta := map[string]any{"miss": miss}
	if marker != "" {
		meta = map[string]any{"marker": marker}
	}
	cp.addInput(trace.Input{Kind: "selfhost", Key: url, Meta: meta})
}

// Shell records a shell step's stdout, keyed by its token and the hash of the
// exact stdin it was given. Its stderr never reaches here.
func (cp *fetchCapture) Shell(token string, input [32]byte, stdout []byte) {
	cp.addInput(trace.Input{Kind: "shell", Key: shellTraceKey(token, input), Body: slices.Clone(stdout)})
}

// shellTraceKey is a shell step's key in a recording: its token and the hash
// of the exact stdin it was given (mod.StdinHash). A replay looks a step up by
// the same key (D176).
func shellTraceKey(token string, input [32]byte) string {
	return token + " " + hex.EncodeToString(input[:])
}

// IngestStdout records an external ingest command's stdout, keyed by the
// command as run.
func (cp *fetchCapture) IngestStdout(stdout []byte) {
	cp.addInput(trace.Input{Kind: "ingest", Key: cp.rec.Ingest, Body: slices.Clone(stdout)})
}

// before records the item as built from the feed entry, ahead of its pipe,
// and returns its handle for after (a step that changes the GUID must not lose
// the record).
func (cp *fetchCapture) before(i *mod.RawItem) *capturedItem {
	raw, err := trace.EncodeItem(i)
	if err != nil {
		raw = nil // the recording keeps the item's title and link without its raw form
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	ci := &capturedItem{idx: len(cp.rec.Items), link: i.Link}
	cp.items[i.GUID] = ci
	cp.rec.Items = append(cp.rec.Items, trace.ItemRec{GUID: i.GUID, Title: i.Title, Link: i.Link, Item: raw})
	return ci
}

// after records what the pipe did to the item: its notes, whether a step
// dropped it or failed on it, and the hash of its post-pipe title and content.
func (cp *fetchCapture) after(ci *capturedItem, i *mod.RawItem, droppedBy string, err error) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	rec := &cp.rec.Items[ci.idx]
	rec.Notes = slices.Clone(i.Notes)
	rec.Dropped, rec.Hash = itemOutcome(i, droppedBy, err)
	if err == nil && !i.Held {
		ci.content = i.Content
	}
}

// heldOutcome is a recording's outcome for an item a step held back for the
// next fetch (D186): never stored, so it has no article and no
// coverage. A replay holds it again (replayHolder), so the recorded pipe
// reproduces it.
const heldOutcome = "held"

// itemOutcome is what a recording keeps of a processed item, and what a
// replay compares with (D176): dropped names the step that dropped it
// (processItemBy's droppedBy, "item" when none is named), is heldOutcome
// for an item a step held (D186) or is "error: …" when the pipe
// failed on it; hash is the sha256 of its post-pipe title and content (where
// the pipe stopped, for a held one), "" for an item that failed.
func itemOutcome(i *mod.RawItem, droppedBy string, err error) (dropped, hash string) {
	if err != nil {
		return "error: " + errText(err), ""
	}
	switch {
	case i.Held:
		dropped = heldOutcome
	case i.Drop:
		dropped = cmp.Or(droppedBy, "item")
	}
	sum := sha256.Sum256([]byte(i.Title + "\x00" + i.Content))
	return dropped, hex.EncodeToString(sum[:])
}

// errText is err's text without the tail of a command's stderr, which
// RunSubprocess folds into its errors and a recording never holds.
func errText(err error) string {
	msg, _, _ := strings.Cut(err.Error(), mod.StderrSep)
	return msg
}

func (cp *fetchCapture) setLang(lang string) {
	cp.mu.Lock()
	cp.rec.Lang = lang
	cp.mu.Unlock()
}

// hasItems reports whether any item was recorded.
func (cp *fetchCapture) hasItems() bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return len(cp.rec.Items) > 0
}

// articles gives each item the session stored its article id.
func (cp *fetchCapture) articles(stored []storedItem) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	for _, s := range stored {
		if ci := cp.items[s.guid]; ci != nil {
			cp.rec.Items[ci.idx].Article = new(s.id)
		}
	}
}

// content is the in-memory side of the recorded item with this GUID, for the
// sink's coverage report: its post-pipe content and its link. ok is false for
// an item the capture never saw.
func (cp *fetchCapture) content(guid uint32) (content, link string, ok bool) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	ci := cp.items[guid]
	if ci == nil {
		return "", "", false
	}
	return ci.content, ci.link, true
}

// heldBytes is what the capture holds in memory: its inputs' bodies, its
// items' entries and their post-pipe contents. The writer's queue is bounded by it
// (recorder M7).
func (cp *fetchCapture) heldBytes() int64 {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	var n int
	for _, in := range cp.rec.Inputs {
		n += len(in.Body)
	}
	for _, it := range cp.rec.Items {
		n += len(it.Item)
	}
	for _, ci := range cp.items {
		n += len(ci.content)
	}
	return int64(n)
}

// aiInputHash is the sha256 of what an AI call is sent of an article: the
// title's length (big-endian, 8 bytes), the title, the content. A summary's
// cache key and a recorded #ai call share it.
func aiInputHash(title, content string) [sha256.Size]byte {
	h := sha256.New()
	// The title's length first, so no title and content split the same
	// bytes another way.
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(title))))
	h.Write([]byte(title))
	h.Write([]byte(content))
	var out [sha256.Size]byte
	h.Sum(out[:0])
	return out
}

// recordingRewriter records each #ai call's answer, then behaves as the
// feedRewriter it wraps. Key: name, the transform's spec digest and the input
// hash; Meta: the outcome and the failure reason; Body: the answer's title and
// content when the call rewrote the article (a kept or failed article's
// content is its input's, which the item holds).
type recordingRewriter struct {
	feedRewriter
	cap *fetchCapture
}

func (r recordingRewriter) Rewrite(ctx context.Context, name string, i *mod.RawItem) (mod.Card, bool) {
	title, content := i.Title, i.Content
	res, t := r.rewriteResult(ctx, name, i)
	if ctx.Err() == nil {
		in := trace.Input{
			Kind: "ai",
			Key:  aiTraceKey(name, t, title, content),
			Meta: map[string]any{"outcome": outcomeName(res.Outcome), "reason": res.Reason},
		}
		if res.Outcome == aitx.Rewritten {
			in.Body, _ = jsonx.Marshal(aiTraceAnswer{res.Title, res.Content})
		}
		r.cap.addInput(in)
	}
	return r.settle(ctx, name, t, i, res)
}

// aiTraceKey is an #ai call's key in a recording: the transform's name, its
// spec digest (zeros when the run holds no transform of that name) and the
// hash of the title and content the call was given. A replay looks the
// answer up by the same key (D176).
func aiTraceKey(name string, t *aitx.Transform, title, content string) string {
	var digest [sha256.Size]byte
	if t != nil {
		digest = t.Digest()
	}
	input := aiInputHash(title, content)
	return name + " " + hex.EncodeToString(digest[:]) + " " + hex.EncodeToString(input[:])
}

// aiTraceAnswer is a recorded #ai call's Body, held only when the call
// rewrote the article.
type aiTraceAnswer struct {
	Title   string `json:"title"`
	Content string `json:"content"`
}

func outcomeName(o aitx.Outcome) string {
	switch o {
	case aitx.Rewritten:
		return "rewritten"
	case aitx.Kept:
		return "kept"
	}
	return "failed"
}

// outcomeOf is outcomeName's inverse; ok is false for a name it never writes.
func outcomeOf(name string) (aitx.Outcome, bool) {
	for _, o := range []aitx.Outcome{aitx.Rewritten, aitx.Kept, aitx.Failed} {
		if outcomeName(o) == name {
			return o, true
		}
	}
	return 0, false
}

// tracedClient is base with its transport wrapped to report each exchange to
// cp; a nil base transport is the SSRF-guarded shared one, never the default.
func tracedClient(base *http.Client, cp *fetchCapture) *http.Client {
	c := *base
	rt := c.Transport
	if rt == nil {
		rt = mod.SafeClient().Transport
	}
	c.Transport = clientTimeout{trace.RecordingTransport(rt, cp.addInput)}
	return &c
}

// clientTimeout keeps a client's Timeout what it is with the client's own
// transport (recorder M2). For a transport net/http does not know, as the
// recording one, the client also closes the request's Cancel at its deadline,
// and the transport below then ends the request as "net/http: request
// canceled"; and the client's suffix ("Client.Timeout exceeded …") then
// depends on its timer having fired first. So one outage would store two
// FetchError texts, recorded or not. The request goes on without Cancel,
// ended by the deadline the client also set on its context, as a known
// transport's is; an error past that deadline waits for the client to close
// Cancel, which it does only once it has marked the timeout.
type clientTimeout struct{ next http.RoundTripper }

func (t clientTimeout) RoundTrip(req *http.Request) (*http.Response, error) {
	cancel := req.Cancel //nolint:staticcheck // SA1019: the client's own, set for this transport (above)
	if cancel == nil {
		return t.next.RoundTrip(req)
	}
	fwd := req.WithContext(req.Context()) // a shallow copy: RoundTrip must not change req
	fwd.Cancel = nil                      //nolint:staticcheck // SA1019: see above
	resp, err := t.next.RoundTrip(fwd)
	if err != nil {
		awaitClientTimeout(req.Context(), cancel)
		return nil, err
	}
	resp.Body = &timeoutBody{ReadCloser: resp.Body, ctx: req.Context(), cancel: cancel}
	return resp, nil
}

// timeoutBody is a body read under a client's Timeout: a read that fails
// past the deadline waits for the client to mark the timeout, as above.
type timeoutBody struct {
	io.ReadCloser
	ctx    context.Context
	cancel <-chan struct{}
}

func (b *timeoutBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		awaitClientTimeout(b.ctx, b.cancel)
	}
	return n, err
}

// awaitClientTimeout returns once the client has closed cancel, when ctx's
// deadline has passed: the client sets that deadline and the timer that
// closes cancel to the same instant. It assumes no traced client combines a
// Timeout with an earlier deadline of the caller's own: the feed fan-out's
// client has a Timeout and its context is only ever cancelled, and the
// steps' client (mod.SafeClient) has none, so carries no Cancel. Such a
// request would wait up to a second here, and should the client's timer
// fire meanwhile, the recorded text would gain the "(Client.Timeout exceeded
// …)" suffix the unrecorded one lacks.
func awaitClientTimeout(ctx context.Context, cancel <-chan struct{}) {
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return
	}
	t := time.NewTimer(time.Second)
	defer t.Stop()
	select {
	case <-cancel:
	case <-t.C:
	}
}
