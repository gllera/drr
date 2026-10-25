package aitx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"drr/internal/jsonx"
)

// batchCallTimeout bounds each batch call (D158): the SDK's batch
// methods set no timeout of their own.
// A var so a test can shorten it.
var batchCallTimeout = 2 * time.Minute

// ErrBatchGone: the API has no such batch (a 404 on get, results or cancel).
var ErrBatchGone = errors.New("aitx: the batch is gone")

// ResultUnknown is the Failure of a result whose type this client does not
// know (D158): that request's failure, final, and the rest of the
// stream still reads, so one new type cannot hold a batch open.
const ResultUnknown = "unknown"

// BatchResult is one request's outcome in an ended batch. Failure is
// "errored", "expired" or "canceled" when Message is nil, or ResultUnknown
// for a result type this client does not know; Err carries an errored
// request's error type and message, or the unknown type.
type BatchResult struct {
	CustomID string
	Message  *anthropic.Message
	Failure  string
	Err      error
}

// BatchParams is p as a batch request's params. The SDK has no converter;
// the fields are copied one by one so the compiler checks them
// (D158).
func BatchParams(p anthropic.MessageNewParams) anthropic.MessageBatchNewParamsRequestParams {
	return anthropic.MessageBatchNewParamsRequestParams{
		Model:        p.Model,
		MaxTokens:    p.MaxTokens,
		System:       p.System,
		Messages:     p.Messages,
		OutputConfig: p.OutputConfig,
		Thinking:     p.Thinking,
	}
}

// gone maps a 404 from get, results or cancel to ErrBatchGone. It runs before
// any classification: ConfigFailure reads a 404 as ModelNotServed.
func gone(err error) error {
	var ae *anthropic.Error
	if errors.As(err, &ae) && ae.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %w", ErrBatchGone, err)
	}
	return err
}

// SendBatch creates a batch of reqs and returns its id.
func SendBatch(ctx context.Context, c anthropic.Client, reqs []anthropic.MessageBatchNewParamsRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, batchCallTimeout)
	defer cancel()
	b, err := c.Messages.Batches.New(ctx, anthropic.MessageBatchNewParams{Requests: reqs})
	if err != nil {
		return "", err
	}
	return b.ID, nil
}

// BatchEnded reports whether the batch has ended.
func BatchEnded(ctx context.Context, c anthropic.Client, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, batchCallTimeout)
	defer cancel()
	b, err := c.Messages.Batches.Get(ctx, id, anthropic.MessageBatchGetParams{})
	if err != nil {
		return false, gone(err)
	}
	return b.ProcessingStatus == anthropic.MessageBatchProcessingStatusEnded, nil
}

// BatchResults reads the ended batch's results whole, then hands them to each
// in the API's order (any order: match on CustomID). The deadline
// (batchCallTimeout) covers only the download, never each's work. If the
// stream fails partway, the error is returned and each is called for nothing:
// results are read whole or not at all, and the next poll reads them again.
// It returns each's first error, or ctx's when it is done.
func BatchResults(ctx context.Context, c anthropic.Client, id string, each func(BatchResult) error) error {
	all, err := readBatchResults(ctx, c, id)
	if err != nil {
		return err
	}
	for _, r := range all {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := each(r); err != nil {
			return err
		}
	}
	return nil
}

func readBatchResults(ctx context.Context, c anthropic.Client, id string) ([]BatchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, batchCallTimeout)
	defer cancel()
	s := c.Messages.Batches.ResultsStreaming(ctx, id, anthropic.MessageBatchResultsParams{})
	defer s.Close()
	var all []BatchResult
	for s.Next() {
		line := s.Current()
		r := BatchResult{CustomID: line.CustomID}
		switch v := line.Result.AsAny().(type) {
		case anthropic.MessageBatchSucceededResult:
			m := v.Message
			r.Message = &m
		case anthropic.MessageBatchErroredResult:
			r.Failure = "errored"
			r.Err = fmt.Errorf("aitx: batch request errored: %s: %s", v.Error.Error.Type, v.Error.Error.Message)
		case anthropic.MessageBatchCanceledResult:
			r.Failure = "canceled"
		case anthropic.MessageBatchExpiredResult:
			r.Failure = "expired"
		default:
			r.Failure = ResultUnknown
			r.Err = fmt.Errorf("aitx: batch result %q has type %q", line.CustomID, line.Result.Type)
		}
		all = append(all, r)
	}
	if err := s.Err(); err != nil {
		return nil, gone(err)
	}
	return all, nil
}

// CancelBatch asks the API to cancel the batch.
func CancelBatch(ctx context.Context, c anthropic.Client, id string) error {
	ctx, cancel := context.WithTimeout(ctx, batchCallTimeout)
	defer cancel()
	_, err := c.Messages.Batches.Cancel(ctx, id, anthropic.MessageBatchCancelParams{})
	return gone(err)
}

// BatchRequest is one article's request, the live call's parameters exactly.
type BatchRequest struct {
	CustomID string
	Estimate int64 // tokens reserved for it
	Size     int   // bytes it adds to the batch body
	params   anthropic.MessageBatchNewParamsRequestParams
}

// BatchRequest builds one article's request as Rewrite builds its call
// (D158). Its error is a *Failure (too-large, bad-answer, config,
// daily-cap), already counted as Rewrite counts it.
func (e *Engine) BatchRequest(t *Transform, customID, title, content string) (BatchRequest, error) {
	doc, params, fail := e.build(t, title, content)
	if fail != nil {
		return BatchRequest{}, fail.failure()
	}
	return e.batchRequest(t, customID, doc.Text, content, params)
}

// batchRequest is params, built over the user message text, as a batch's
// request with its reservation and its size: an article's (BatchRequest) or
// a digest's (DigestRequest, D159). Its error is a *Failure,
// counted.
func (e *Engine) batchRequest(t *Transform, customID, text, content string, params anthropic.MessageNewParams) (BatchRequest, error) {
	system := t.System()
	schema, err := jsonx.Marshal(t.Schema())
	if err != nil {
		return BatchRequest{}, e.failed(t, content, "bad-answer", fmt.Errorf("aitx: schema: %w", err), true).failure()
	}
	return BatchRequest{
		CustomID: customID,
		Estimate: estimate(t, text),
		Size:     len(system) + len(text) + len(schema) + 1024,
		params:   BatchParams(params),
	}, nil
}

// estimate is the tokens a request under t over the user message text is
// taken to cost when its usage is unknown: a batch request's reservation
// (batchRequest), and a live digest call its caller cut once the request was
// out (Digest, D159).
func estimate(t *Transform, text string) int64 {
	return int64(len(t.System())+len(text))/3 + 2000
}

// SendBatch sends reqs as one batch. A configuration failure stops the
// engine (callError); a 404 here means a wrong base URL, so it is not gone.
func (e *Engine) SendBatch(ctx context.Context, reqs []BatchRequest) (string, error) {
	out := make([]anthropic.MessageBatchNewParamsRequest, len(reqs))
	for i, r := range reqs {
		out[i] = anthropic.MessageBatchNewParamsRequest{CustomID: r.CustomID, Params: r.params}
	}
	id, err := SendBatch(ctx, e.client, out)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("aitx: %w", ctx.Err())
		}
		_, err = e.callError(err)
		return "", err
	}
	return id, nil
}

// BatchEnded reports whether batch id has ended; a 404 is ErrBatchGone.
func (e *Engine) BatchEnded(ctx context.Context, id string) (bool, error) {
	return BatchEnded(ctx, e.client, id)
}

// BatchResults streams batch id's results to each.
func (e *Engine) BatchResults(ctx context.Context, id string, each func(BatchResult) error) error {
	return BatchResults(ctx, e.client, id, each)
}

// CancelBatch cancels batch id.
func (e *Engine) CancelBatch(ctx context.Context, id string) error {
	return CancelBatch(ctx, e.client, id)
}
