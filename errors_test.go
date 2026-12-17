package emma

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func response(status int, method, path string) *http.Response {
	return &http.Response{StatusCode: status, Body: http.NoBody, Request: &http.Request{Method: method, URL: &url.URL{Path: path}}}
}

func TestNewAPIError_Envelope(t *testing.T) {
	body := []byte(`{"code":"FORBIDDEN","message":"The requested scope hierarchy is incoherent","details":{"reason":"ERR_FORBIDDEN"}}`)
	resp := response(403, "POST", "/external/v2/companies/c/orders")
	defer func() { _ = resp.Body.Close() }()
	e := NewAPIError(resp, body)

	if e.StatusCode != 403 || e.Code != "FORBIDDEN" || e.Method != "POST" || e.Path != "/external/v2/companies/c/orders" {
		t.Errorf("unexpected %+v", e)
	}
	if e.Reason() != "ERR_FORBIDDEN" {
		t.Errorf("Reason = %q", e.Reason())
	}
	if e.BodyPreview != string(body) {
		t.Errorf("BodyPreview = %q", e.BodyPreview)
	}
	want := "emma: POST /external/v2/companies/c/orders: HTTP 403 FORBIDDEN: The requested scope hierarchy is incoherent"
	if e.Error() != want {
		t.Errorf("Error() = %q", e.Error())
	}

	var target *APIError
	if !errors.As(fmt.Errorf("wrapped: %w", e), &target) || target != e {
		t.Error("errors.As does not find the *APIError")
	}
}

func TestNewAPIError_NotAnEnvelope(t *testing.T) {
	tests := map[string]struct{ body, message string }{
		"html":         {"<html>bad gateway</html>", "bad gateway"},
		"empty":        {"", "API answered HTTP 502"},
		"JSON no code": {`{"error":"x"}`, "x"},
		"JSON no text": {`{"status":502}`, "API answered HTTP 502"},
		"JSON array":   {`["a"]`, "API answered HTTP 502"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			e := apiErrorFor(502, "GET", "/external/v2/products", []byte(tc.body))
			if e.Code != "UNKNOWN" || e.Message != tc.message || e.Details != nil || e.Reason() != "" {
				t.Errorf("unexpected %+v", e)
			}
		})
	}
}

// apiErrorFor builds an APIError from a synthetic response to method path.
func apiErrorFor(status int, method, path string, body []byte) *APIError {
	resp := response(status, method, path)
	defer func() { _ = resp.Body.Close() }()
	return NewAPIError(resp, body)
}

func TestNewAPIError_NullOrOddDetails(t *testing.T) {
	e := apiErrorFor(400, "GET", "/x", []byte(`{"code":"BAD_REQUEST","details":null}`))
	if e.Details != nil || e.Message != "API answered HTTP 400" {
		t.Errorf("unexpected %+v", e)
	}
	e = apiErrorFor(400, "GET", "/x", []byte(`{"code":"BAD_REQUEST","details":["a"]}`))
	if e.Reason() != "" {
		t.Errorf("Reason of an array = %q", e.Reason())
	}
}

func TestNewAPIError_NilResponse(t *testing.T) {
	e := NewAPIError(nil, nil)
	if e.StatusCode != 0 || e.Method != "" || e.Path != "" {
		t.Errorf("unexpected %+v", e)
	}
	e = NewAPIError(&http.Response{StatusCode: 500, Request: &http.Request{Method: "GET"}}, nil)
	if e.StatusCode != 500 || e.Method != "GET" || e.Path != "" {
		t.Errorf("unexpected %+v", e)
	}
}

func TestNewAPIError_PreviewIsCappedOnARuneBoundary(t *testing.T) {
	body := []byte(strings.Repeat("a", bodyPreviewLimit-1) + strings.Repeat("ж", 10))
	e := apiErrorFor(500, "GET", "/x", body)
	if len(e.BodyPreview) > bodyPreviewLimit {
		t.Errorf("preview is %d bytes, cap %d", len(e.BodyPreview), bodyPreviewLimit)
	}
	if !utf8.ValidString(e.BodyPreview) {
		t.Error("preview split a rune")
	}
	if !strings.HasPrefix(string(body), e.BodyPreview) {
		t.Error("preview is not a prefix of the body")
	}
}

// errors.Is on a DecodeError works through Unwrap.
func TestDecodeError_Unwrap(t *testing.T) {
	inner := errors.New("boom")
	e := &DecodeError{Source: "token", Op: "POST /v1/issue-token", Err: inner}
	if !errors.Is(e, inner) || !strings.Contains(e.Error(), "POST /v1/issue-token") || !strings.Contains(e.Error(), "token") {
		t.Errorf("DecodeError %q", e.Error())
	}
}

func TestAPIError_NonEnvelopeBody(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"spring default", `{"timestamp":"2026-12-03T10:00:00Z","status":403,"error":"Forbidden","message":"Access Denied: need MANAGE","path":"/x"}`, "need MANAGE"},
		{"rfc7807", `{"type":"about:blank","title":"Forbidden","status":403,"detail":"need MANAGE"}`, "need MANAGE"},
		{"html", "<html><head><title>502</title><style>p{}</style></head><body><h1>502 Bad Gateway</h1></body></html>", "Bad Gateway"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := apiErrorFor(403, "GET", "/x", []byte(tc.body))
			if e.Code != "UNKNOWN" || !strings.Contains(e.Message, tc.want) || !strings.Contains(e.Error(), tc.want) {
				t.Errorf("Code %q, Message %q, Error %q; want %q", e.Code, e.Message, e.Error(), tc.want)
			}
			if strings.ContainsAny(e.Message, "<>") || e.BodyPreview != tc.body {
				t.Errorf("Message %q, BodyPreview %q", e.Message, e.BodyPreview)
			}
		})
	}
	long := apiErrorFor(500, "GET", "/x", []byte("<p>"+strings.Repeat("x", 500)+"</p>"))
	if n := utf8.RuneCountInString(long.Message); n > messageLimit+1 {
		t.Errorf("message has %d runes", n)
	}
}

func TestAPIError_MissingEnvelopeKeepsPreview(t *testing.T) {
	for _, body := range []string{"<html>x</html>", `{"error":"x"}`, `{"message":"only a message"}`} {
		e := apiErrorFor(500, "GET", "/x", []byte(body))
		if e.Code != "UNKNOWN" || e.BodyPreview != body {
			t.Errorf("body %q: Code %q, BodyPreview %q", body, e.Code, e.BodyPreview)
		}
	}
	// With an envelope the message stays the envelope's.
	e := apiErrorFor(500, "GET", "/x", []byte(`{"code":"X","message":"m","detail":"d"}`))
	if e.Code != "X" || e.Message != "m" {
		t.Errorf("unexpected %+v", e)
	}
}

func TestAPIError_RetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	date := func(d time.Duration) string { return now.Add(d).UTC().Format(http.TimeFormat) }
	cases := map[string]time.Duration{
		"":                     0,
		"7":                    7 * time.Second,
		"0":                    0,
		"-5":                   0,
		"soon":                 0,
		"86400":                24 * time.Hour,
		"86401":                0,
		"99999999999":          0,
		date(90 * time.Second): 90 * time.Second,
		date(-time.Minute):     0,
		date(48 * time.Hour):   0,
	}
	for v, want := range cases {
		if got := parseRetryAfter(v, now); got != want {
			t.Errorf("Retry-After %q = %v, want %v", v, got, want)
		}
	}
	if got := parseRetryAfter(" 30 ", now); got != 30*time.Second {
		t.Errorf("Retry-After with spaces = %v, want 30s", got)
	}
	resp := response(429, "GET", "/x")
	defer func() { _ = resp.Body.Close() }()
	resp.Header = http.Header{"Retry-After": []string{"12"}}
	if e := NewAPIError(resp, nil); e.RetryAfter != 12*time.Second {
		t.Errorf("RetryAfter = %v", e.RetryAfter)
	}
	if e := apiErrorFor(429, "GET", "/x", nil); e.RetryAfter != 0 {
		t.Errorf("RetryAfter without a header = %v", e.RetryAfter)
	}
}

func TestAPIError_RedirectMessage(t *testing.T) {
	resp := response(302, "GET", "/x")
	defer func() { _ = resp.Body.Close() }()
	resp.Header = http.Header{"Location": []string{"https://evil.example/steal"}}
	e := NewAPIError(resp, nil)
	if !strings.Contains(e.Message, "redirect to https://evil.example/steal refused") {
		t.Errorf("Message %q", e.Message)
	}
}

// TestNewAPIError_RefusalFailuresInDetails guards the broker v0.2.3 order
// refusal: a 422 whose details carry reason ERR_VALIDATION and a failures[]
// list (here the placed node group refusal the spec documents). The SDK keeps
// details verbatim, so callers read failures[] from APIError.Details. The body
// follows the spec's description, not a captured response.
func TestNewAPIError_RefusalFailuresInDetails(t *testing.T) {
	details := `{"reason":"ERR_VALIDATION","failures":[{"kind":"PREREQUISITE_UNSATISFIABLE","message":"Action rejected: INVALID_NODE_GROUP_VM_CONFIGURATIONS: line 2 vmConfigurations[0].subnetInstanceId names an instance the line does not link to"}]}`
	body := []byte(`{"code":"UNPROCESSABLE_ENTITY","message":"Order refused","details":` + details + `}`)
	resp := response(422, "POST", "/external/v2/companies/c/project-groups/g/projects/p/orders")
	defer func() { _ = resp.Body.Close() }()
	e := NewAPIError(resp, body)

	if string(e.Details) != details {
		t.Fatalf("Details = %s", e.Details)
	}
	if e.Reason() != "ERR_VALIDATION" {
		t.Errorf("Reason = %q", e.Reason())
	}
	var d struct {
		Failures []struct {
			Kind    string `json:"kind"`
			Message string `json:"message"`
		} `json:"failures"`
	}
	if err := json.Unmarshal(e.Details, &d); err != nil || len(d.Failures) != 1 {
		t.Fatalf("failures not decodable from Details: %v %+v", err, d)
	}
	if d.Failures[0].Kind != "PREREQUISITE_UNSATISFIABLE" || !strings.HasPrefix(d.Failures[0].Message, "Action rejected: INVALID_NODE_GROUP_VM_CONFIGURATIONS:") {
		t.Errorf("failure = %+v", d.Failures[0])
	}
}
