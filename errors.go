package emma

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// bodyPreviewLimit caps [APIError.BodyPreview].
const bodyPreviewLimit = 2 << 10

// APIError is a non-2xx answer from the API. Match it with errors.As:
//
//	var apiErr *emma.APIError
//	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound { … }
//
// The platform's error envelope is {code, message, details}; when the body is
// not that envelope, Code is "UNKNOWN", Message carries the body's message,
// detail, title or error text (or, for a non-JSON body, its first 200
// characters without markup) and BodyPreview carries the start of the body.
type APIError struct {
	// StatusCode is the HTTP status, for example 403.
	StatusCode int
	// Code is the envelope's code, for example "FORBIDDEN", or "UNKNOWN".
	Code string
	// Message is the envelope's message, or a generic one naming the status.
	Message string
	// Details is the envelope's details object verbatim, or nil.
	Details json.RawMessage
	// Method and Path name the request that failed, for example "POST" and
	// "/external/v2/products".
	Method, Path string
	// BodyPreview is the start of the response body, at most 2 KiB.
	BodyPreview string
	// RetryAfter is the server's Retry-After (delta-seconds or an HTTP date)
	// as a wait from now; 0 when the header is absent or unreadable.
	RetryAfter time.Duration
}

// unknownErrorCode is the Code of an error whose body is not the envelope.
const unknownErrorCode = "UNKNOWN"

// NewAPIError builds an [*APIError] from a response and its already-read
// body. With a generated client, pass the response's HTTPResponse and Body:
//
//	r, err := c.Gen().Broker().GetProductWithResponse(ctx, key)
//	if err == nil && r.JSON200 == nil {
//		err = emma.NewAPIError(r.HTTPResponse, r.Body)
//	}
func NewAPIError(resp *http.Response, body []byte) *APIError {
	e := &APIError{Code: unknownErrorCode, BodyPreview: preview(body)}
	if resp != nil {
		e.StatusCode = resp.StatusCode
		e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		if resp.Request != nil {
			e.Method = resp.Request.Method
			if resp.Request.URL != nil {
				e.Path = resp.Request.URL.Path
			}
		}
	}
	var env struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	}
	if json.Unmarshal(body, &env) == nil && env.Code != "" {
		e.Code, e.Message = env.Code, env.Message
		if len(env.Details) > 0 && string(env.Details) != "null" {
			e.Details = env.Details
		}
	}
	if e.Message == "" && resp != nil && e.StatusCode/100 == 3 {
		// The body of a redirect is the server's "Found" page: name the
		// target (without its query, which may carry a credential) instead.
		if loc := resp.Header.Get("Location"); loc != "" {
			loc, _, _ = strings.Cut(loc, "?")
			loc, _, _ = strings.Cut(loc, "#")
			e.Message = "redirect to " + clip(loc) + " refused"
		}
	}
	if e.Message == "" && e.Code == unknownErrorCode {
		e.Message = looseMessage(body)
	}
	if e.Message == "" {
		e.Message = fmt.Sprintf("API answered HTTP %d", e.StatusCode)
	}
	return e
}

// Error describes the failure as "<METHOD> <path>: HTTP <status> <code>: <message>".
func (e *APIError) Error() string {
	return fmt.Sprintf("emma: %s %s: HTTP %d %s: %s", e.Method, e.Path, e.StatusCode, e.Code, e.Message)
}

// Reason returns details.reason, the broker's refusal reason such as
// "ERR_SCOPE_INCOHERENT", or "" when the details carry none.
func (e *APIError) Reason() string {
	var d struct {
		Reason string `json:"reason"`
	}
	if len(e.Details) == 0 || json.Unmarshal(e.Details, &d) != nil {
		return ""
	}
	return d.Reason
}

func preview(body []byte) string {
	if len(body) <= bodyPreviewLimit {
		return strings.ToValidUTF8(string(body), "")
	}
	cut := bodyPreviewLimit
	for cut > 0 && !utf8.RuneStart(body[cut]) {
		cut--
	}
	return strings.ToValidUTF8(string(body[:cut]), "")
}

// messageLimit caps a message taken from a body that is not the envelope.
const messageLimit = 200

var (
	markup     = regexp.MustCompile(`(?is)<(script|style)\b.*?</\s*(script|style)\s*>|<[^>]*>`)
	whitespace = regexp.MustCompile(`\s+`)
)

// looseMessage reads the text of a body that is not the platform envelope: the
// message, detail, title or error member of a JSON object (Spring's default
// error, RFC 7807), else the markup-free start of a text body. "" when there
// is none.
func looseMessage(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(trimmed), &obj) != nil {
			return ""
		}
		for _, k := range []string{"message", "detail", "title", "error"} {
			var text string
			if json.Unmarshal(obj[k], &text) == nil && strings.TrimSpace(text) != "" {
				return clip(text)
			}
		}
		return ""
	}
	return clip(markup.ReplaceAllString(trimmed, " "))
}

func clip(text string) string {
	text = strings.TrimSpace(whitespace.ReplaceAllString(strings.ToValidUTF8(text, ""), " "))
	if utf8.RuneCountInString(text) <= messageLimit {
		return text
	}
	return string([]rune(text)[:messageLimit]) + "…"
}

// parseRetryAfter reads a Retry-After value: delta-seconds or an HTTP date.
// Absent, negative, past or unreadable values are 0.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs <= 0 || secs > int64(24*time.Hour/time.Second) {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		if d := at.Sub(now); d > 0 && d <= 24*time.Hour {
			return d
		}
	}
	return 0
}

// DecodeError is an answer the SDK could not read: a body that is not the
// JSON the route promises (an HTML error page from a proxy, a truncated
// body). Match it with errors.As. It never carries a body: the text is the
// decoder's.
type DecodeError struct {
	// Source is "token" for the token endpoint and "api" for every other
	// call.
	Source string
	// Op names the call, for example "Plans.Get" or "POST /v1/issue-token".
	Op string
	// Err is the decoder's error.
	Err error
}

// Error names the source, the call and the decoder's complaint.
func (e *DecodeError) Error() string {
	return fmt.Sprintf("emma: %s: undecodable %s answer: %v", e.Op, e.Source, e.Err)
}

// Unwrap returns the decoder's error.
func (e *DecodeError) Unwrap() error { return e.Err }

// parseAnswer sends a raw generated call and parses its answer with the
// generated parse function, the two halves of a generated …WithResponse.
// A transport failure, an unreadable body and an unreadable 2xx go through
// decodeErr as before. An answer of status 400 or more that is not the JSON
// its spec declares (a proxy's page labelled JSON, broker main's declared
// 502 answered by a gateway) is parsed again without its Content-Type, so
// the parser keeps only the status and the body: the caller's error path
// then makes it the plain [*APIError], with the status, the body preview
// and any sentinel the caller joins (such as [ErrInstanceGone]), instead of
// a [*DecodeError].
func parseAnswer[R any](op string, send func() (*http.Response, error), parse func(*http.Response) (R, error)) (R, error) {
	var zero R
	resp, err := send()
	if err != nil {
		return zero, decodeErr(op, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return zero, decodeErr(op, err)
	}
	read := *resp
	read.Body = io.NopCloser(bytes.NewReader(body))
	r, err := parse(&read)
	if err != nil && resp.StatusCode >= http.StatusBadRequest {
		untyped := *resp
		untyped.Body = io.NopCloser(bytes.NewReader(body))
		untyped.Header = resp.Header.Clone()
		untyped.Header.Del("Content-Type")
		r, err = parse(&untyped)
	}
	if err != nil {
		return zero, decodeErr(op, err)
	}
	return r, nil
}

// decodeErr turns a JSON decoding failure of an API answer into a
// [*DecodeError]; any other error (a transport or context error) is returned
// as it is.
func decodeErr(op string, err error) error {
	if err == nil {
		return nil
	}
	var de *DecodeError
	if errors.As(err, &de) {
		return err
	}
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	if errors.As(err, &syn) || errors.As(err, &typ) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &DecodeError{Source: "api", Op: op, Err: err}
	}
	return err
}
