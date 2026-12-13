// Package api is a client of VersionLock's snapshot API, contract 1. Its
// fixtures are in testdata/contract.
package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Contract is the API contract this client speaks.
const Contract = 1

// Error codes (snapshot-api.md §1.2). Tests check them against the
// contract's error-codes.v1.json.
const (
	CodeUnauthorized        = "unauthorized"
	CodeSiteDisabled        = "site_disabled"
	CodeAccountSuspended    = "account_suspended"
	CodeNotFound            = "not_found"
	CodeUnknownRoute        = "unknown_route"
	CodeMethodNotAllowed    = "method_not_allowed"
	CodeTooLarge            = "too_large"
	CodeMalformedJSON       = "malformed_json"
	CodeUnsupportedContract = "unsupported_contract"
	CodeInvalidField        = "invalid_field"
	CodeRateLimited         = "rate_limited"
	CodeUnavailable         = "unavailable"
	CodeInternalError       = "internal_error"
)

// Codes lists every error code with its HTTP status.
var Codes = map[string]int{
	CodeUnauthorized:        401,
	CodeSiteDisabled:        403,
	CodeAccountSuspended:    403,
	CodeNotFound:            404,
	CodeUnknownRoute:        404,
	CodeMethodNotAllowed:    405,
	CodeTooLarge:            413,
	CodeMalformedJSON:       400,
	CodeUnsupportedContract: 400,
	CodeInvalidField:        422,
	CodeRateLimited:         429,
	CodeUnavailable:         503,
	CodeInternalError:       500,
}

// Limits of a request (snapshot-api.md §3.1).
const (
	MaxBody         = 16 << 20 // as sent, gzipped
	MaxInflated     = 64 << 20
	MaxFiles        = 200
	MaxFileContent  = 32 << 20
	MaxExplicitPkgs = 20000
)

// Statuses of a snapshot (§4).
const (
	StatusQueued     = "queued"
	StatusProcessing = "processing"
	StatusDone       = "done"
	StatusFailed     = "failed"
)

// Accepted is the answer to a POST (§3.4).
type Accepted struct {
	Contract   int    `json:"contract"`
	SnapshotID string `json:"snapshot_id"`
	Status     string `json:"status"`
	ReceivedAt string `json:"received_at"`
}

// Status is a snapshot's state (§4).
type Status struct {
	Contract   int      `json:"contract"`
	SnapshotID string   `json:"snapshot_id"`
	Status     string   `json:"status"`
	ReceivedAt string   `json:"received_at"`
	Result     *Result  `json:"result"`
	Failure    *Failure `json:"failure"`
}

// Finished reports whether the snapshot will not change any more.
func (s *Status) Finished() bool {
	return s.Status == StatusDone || s.Status == StatusFailed
}

// Result is what the worker made of a snapshot.
type Result struct {
	ProcessedAt     string       `json:"processed_at"`
	Changed         bool         `json:"changed"`
	Superseded      bool         `json:"superseded"`
	PackageCount    int          `json:"package_count"`
	UnknownVersions int          `json:"unknown_versions"`
	Files           []FileResult `json:"files"`
	Unparsed        []Unparsed   `json:"unparsed"`
	Findings        Findings     `json:"findings"`
	Top             []Finding    `json:"top"`
}

// FileResult is one parsed file.
type FileResult struct {
	Path      string `json:"path"`
	Parser    string `json:"parser"`
	Ecosystem string `json:"ecosystem"`
	Packages  int    `json:"packages"`
}

// Unparsed is a file nothing took, or that failed.
type Unparsed struct {
	Path    string  `json:"path"`
	Reason  string  `json:"reason"`
	Message *string `json:"message"`
}

// Findings counts all open findings of the site in the scope, by severity.
type Findings struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
	Unknown  int `json:"unknown"`
}

// Finding is one of the most severe open findings.
type Finding struct {
	AdvisoryID string   `json:"advisory_id"`
	Aliases    []string `json:"aliases"`
	Severity   string   `json:"severity"`
	Summary    string   `json:"summary"`
	URL        string   `json:"url"`
	Ecosystem  string   `json:"ecosystem"`
	Name       string   `json:"name"`
	Versions   []string `json:"versions"`
	FixedIn    []string `json:"fixed_in"`
}

// Failure says why a snapshot could not be processed.
type Failure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error is a request that did not succeed. Status 0 is a network failure.
type Error struct {
	Status     int
	Code       string
	Message    string
	Field      string
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	var b strings.Builder
	if e.Status == 0 {
		b.WriteString("network error")
	} else {
		fmt.Fprintf(&b, "HTTP %d", e.Status)
	}
	if e.Code != "" {
		b.WriteString(" " + e.Code)
	}
	if e.Message != "" {
		b.WriteString(": " + e.Message)
	}
	if e.Field != "" {
		b.WriteString(" (" + e.Field + ")")
	}
	return b.String()
}

// Retryable reports whether the same request may succeed later: a network
// failure, 429 or 5xx (§1.2). Every other 4xx is final.
func (e *Error) Retryable() bool {
	return e.Status == 0 || e.Status == 429 || e.Status >= 500
}

// Client talks to one VersionLock API with one site token.
type Client struct {
	base      *url.URL
	token     string
	userAgent string
	http      *http.Client

	// Attempts is how often a retryable request is tried, at least once.
	Attempts int
	// MaxWait caps a Retry-After.
	MaxWait time.Duration
	// Sleep waits between attempts; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

var tokenPattern = regexp.MustCompile(`^vls_[A-Za-z0-9_-]{43}$`)

// ValidToken reports whether s has the form of a site token (§1.1).
func ValidToken(s string) bool {
	return tokenPattern.MatchString(s)
}

// New returns a client of the API at base, such as
// https://versionlock.com/api/v1.
func New(base, token, userAgent string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("the API address %q is not a URL", base)
	}
	// A token travels only over TLS, except to this machine.
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return nil, fmt.Errorf("the API address must use https: %s", base)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("the API address must not carry credentials, a query or a fragment")
	}
	return &Client{
		base:      u,
		token:     token,
		userAgent: userAgent,
		http: &http.Client{
			Timeout: 60 * time.Second,
			// A redirect would carry the token, or turn a POST into a GET.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		Attempts: 4,
		MaxWait:  60 * time.Second,
		Sleep:    sleep,
	}, nil
}

// Base is the API address, without a trailing slash.
func (c *Client) Base() string {
	return c.base.String()
}

// Push sends a snapshot body (JSON, not yet compressed).
func (c *Client) Push(ctx context.Context, body []byte) (*Accepted, error) {
	gz, err := Gzip(body)
	if err != nil {
		return nil, err
	}
	var a Accepted
	err = c.do(ctx, http.MethodPost, "/snapshots", gz, http.StatusAccepted, &a)
	if err != nil {
		return nil, err
	}
	if !idPattern.MatchString(a.SnapshotID) {
		return nil, &Error{Status: http.StatusAccepted, Message: "the answer has no usable snapshot_id"}
	}
	return &a, nil
}

var idPattern = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)

// Status reads a snapshot's state, and the body as the API sent it.
func (c *Client) Status(ctx context.Context, id string) (*Status, json.RawMessage, error) {
	if !idPattern.MatchString(id) {
		return nil, nil, fmt.Errorf("%q is not a snapshot id", id)
	}
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, "/snapshots/"+id, nil, http.StatusOK, &raw); err != nil {
		return nil, nil, err
	}
	var s Status
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, nil, &Error{Status: http.StatusOK, Message: "the answer does not parse: " + err.Error()}
	}
	return &s, raw, nil
}

// Gzip compresses a body.
func Gzip(body []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(body); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// do sends a request, retrying what §1.2 says may be retried, and decodes
// the expected answer into out.
func (c *Client) do(ctx context.Context, method, path string, body []byte, want int, out any) error {
	attempts := max(c.Attempts, 1)
	var last *Error
	for i := range attempts {
		if i > 0 {
			wait := last.RetryAfter
			if wait <= 0 {
				wait = time.Duration(1<<i) * time.Second // 2 s, 4 s, 8 s
			}
			wait = min(wait, c.MaxWait)
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) < wait {
				return last
			}
			if err := c.Sleep(ctx, wait); err != nil {
				return last
			}
		}
		err := c.once(ctx, method, path, body, want, out)
		if err == nil {
			return nil
		}
		var apiErr *Error
		if !errors.As(err, &apiErr) || !apiErr.Retryable() {
			return err
		}
		last = apiErr
	}
	return last
}

func (c *Client) once(ctx context.Context, method, path string, body []byte, want int, out any) error {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.String()+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", "gzip")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &Error{Message: stripToken(err.Error(), c.token)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return &Error{Message: err.Error()}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return &Error{Status: resp.StatusCode, Message: "the API address redirects to " + resp.Header.Get("Location") + "; use that address"}
	}
	if resp.StatusCode != want {
		e := &Error{Status: resp.StatusCode, RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
				Field   string `json:"field"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &env) == nil && env.Error.Code != "" {
			e.Code, e.Message, e.Field = env.Error.Code, env.Error.Message, env.Error.Field
		} else {
			e.Message = http.StatusText(resp.StatusCode)
		}
		return e
	}
	var head struct {
		Contract int `json:"contract"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return &Error{Status: resp.StatusCode, Message: "the answer is not JSON; is the API address right?"}
	}
	if head.Contract != Contract {
		return &Error{Status: resp.StatusCode, Code: CodeUnsupportedContract, Message: fmt.Sprintf("the API speaks contract %d and this CLI contract %d; update the CLI", head.Contract, Contract)}
	}
	if raw, ok := out.(*json.RawMessage); ok {
		*raw = append((*raw)[:0], data...)
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &Error{Status: resp.StatusCode, Message: "the answer does not parse: " + err.Error()}
	}
	return nil
}

func retryAfter(h string) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(h)); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		return time.Until(t)
	}
	return 0
}

// stripToken keeps a token out of an error that might quote a request.
func stripToken(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "vls_…")
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
