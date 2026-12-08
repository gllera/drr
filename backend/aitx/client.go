// D140: client.go is what the Engine shares with the sorter's classifier
// (categorize.go, D136): the client, the effort and base-URL checks, the
// answer's text, a refusal's error and the configuration's failures. Each
// caller keeps its own flag names in its messages and its own split of the
// other failures.
package aitx

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// NewClient builds a client that uses key and nothing from the environment:
// WithoutEnvironmentDefaults keeps the SDK's default chain (ANTHROPIC_API_KEY,
// ANTHROPIC_AUTH_TOKEN, an ant profile, ANTHROPIC_BASE_URL,
// ANTHROPIC_CUSTOM_HEADERS) out, so the host's environment can neither swap
// the key nor add a credential beside it. Its http.Client is its own, not
// http.DefaultClient: a call's deadline is its context's, and nothing else in
// the process shares it. An empty baseURL is the SDK's default.
func NewClient(key, baseURL string) anthropic.Client {
	opts := []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(key),
		option.WithHTTPClient(&http.Client{}),
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return anthropic.NewClient(opts...)
}

// ParseEffort reads an effort flag's value; ok is false unless it is low,
// medium or high.
func ParseEffort(s string) (effort anthropic.OutputConfigEffort, ok bool) {
	switch effort = anthropic.OutputConfigEffort(s); effort {
	case anthropic.OutputConfigEffortLow, anthropic.OutputConfigEffortMedium, anthropic.OutputConfigEffortHigh:
		return effort, true
	}
	return "", false
}

// ValidBaseURL reports whether s can be a client's base URL: empty (the SDK's
// default), or an http or https URL with a host. A caller refuses anything
// else at startup as a configuration error (D136), rather than meet the SDK's
// plain error on the first call.
func ValidBaseURL(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// AnswerText is the text of msg's answer: its text blocks, in order, and
// nothing of the others (thinking).
func AnswerText(msg *anthropic.Message) string {
	var text strings.Builder
	for _, b := range msg.Content {
		if t, ok := b.AsAny().(anthropic.TextBlock); ok {
			text.WriteString(t.Text)
		}
	}
	return text.String()
}

// RefusalError is the error of a call the model refused: what, followed by
// the refusal's category in parentheses when the API names one.
func RefusalError(what string, msg *anthropic.Message) error {
	if cat := msg.StopDetails.Category; cat != "" {
		return fmt.Errorf("%s (%s)", what, cat)
	}
	return errors.New(what)
}

// ConfigCause is why a failed call is the operator's configuration's to fix,
// not the request's: no retry, batch or article mends one (ConfigFailure).
type ConfigCause int

const (
	// NotConfig is every other failure.
	NotConfig ConfigCause = iota
	// KeyRefused: the API refused the key (401, 403).
	KeyRefused
	// BillingRefused: the API refused the account's billing (402).
	BillingRefused
	// ModelNotServed: a 404 on the Messages endpoint, a model the account
	// cannot use (or a wrong base URL).
	ModelNotServed
	// Unreachable: a transport failure no retry mends
	// (PermanentTransportFailure).
	Unreachable
)

// ConfigFailure classifies an SDK call's error by the API's status, with
// errors.As into the SDK's error type, or by its cause, never by its message
// (the AI-transforms design §5.1, D136): 402 (billing) and 404 join the AI-transforms design §5.1's 401 and 403, and
// a transport failure no retry mends joins them. The sorter stops its round
// on one and the Engine stops for good (D140); every other failure is
// NotConfig, for the caller to split.
func ConfigFailure(err error) ConfigCause {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return KeyRefused
		case http.StatusPaymentRequired:
			return BillingRefused
		case http.StatusNotFound:
			return ModelNotServed
		}
		return NotConfig
	}
	if PermanentTransportFailure(err) {
		return Unreachable
	}
	return NotConfig
}

// PermanentTransportFailure reports a transport failure no retry can mend
// and no passing condition can heal (D136), by type, never by
// message: a server certificate that names another host or chains to no
// trusted authority (or is invalid in another way than by its dates), or a
// request the transport refused to send because its URL is unusable, which
// the http.Client reports as a *url.Error whose cause is no network error and
// whose URL does not parse, names a scheme other than http and https, or has
// no host. The last test is the URL's own, not just the cause's type: a
// temporary failure can surface with a cause that is no net.Error too (an
// HTTP/2 stream's), and a configuration error stops sorting, and the AI
// transforms, until drr restarts, so only a cause that cannot heal on its own
// may be one. A host the resolver says does not exist (a resolver can answer
// NXDOMAIN before the network is up), an expired or not-yet-valid certificate
// (a host that boots with a wrong clock heals once NTP syncs), a refused
// connection, a reset (a syscall.Errno, so a net.Error), a resolver failing or
// timing out, a deadline and an EOF stay temporary (categorize.go's
// transportFailure). Shared by the sorter's calls and the Engine's (D140).
func PermanentTransportFailure(err error) bool {
	var (
		unknownCA x509.UnknownAuthorityError
		badHost   x509.HostnameError
		badCert   x509.CertificateInvalidError
	)
	if errors.As(err, &unknownCA) || errors.As(err, &badHost) {
		return true
	}
	if errors.As(err, &badCert) {
		return badCert.Reason != x509.Expired
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		return false
	}
	var netErr net.Error
	if errors.As(ue.Err, &netErr) || errors.Is(ue.Err, io.EOF) || errors.Is(ue.Err, io.ErrUnexpectedEOF) ||
		errors.Is(ue.Err, context.DeadlineExceeded) || errors.Is(ue.Err, context.Canceled) {
		return false
	}
	u, perr := url.Parse(ue.URL)
	return perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == ""
}
