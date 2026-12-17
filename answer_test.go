package emma

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
	"github.com/emma-community/emma-go-sdk-v3/gen/preset"
)

// answerCalls is every method whose generated call goes through
// parseAnswer, with an error status its operation declares as JSON.
var answerCalls = []struct {
	name   string
	status int
	call   func(context.Context, *Client) error
}{
	{"Client.ProviderAccounts", 503, func(ctx context.Context, c *Client) error { _, err := c.ProviderAccounts(ctx); return err }},
	{"Client.ResolveConfiguration", 503, func(ctx context.Context, c *Client) error {
		_, err := c.ResolveConfiguration(ctx, ConfigurationRequest{})
		return err
	}},
	{"Client.ResolvePrerequisites", 503, func(ctx context.Context, c *Client) error {
		_, err := c.ResolvePrerequisites(ctx, PrerequisiteRequest{})
		return err
	}},
	{"Client.Price", 503, func(ctx context.Context, c *Client) error { _, err := c.Price(ctx, PriceRequest{}); return err }},
	{"Client.CheckLimits", 503, func(ctx context.Context, c *Client) error { _, err := c.CheckLimits(ctx, LimitRequest{}); return err }},
	{"Instances.List", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Instances().List(ctx, InstanceFilter{}, PageRequest{})
		return err
	}},
	{"Instances.Get", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Instances().Get(ctx, recordedInstance)
		return err
	}},
	{"Instances.Operations", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Instances().Operations(ctx, recordedInstance)
		return err
	}},
	{"Instances.Patch", 500, func(ctx context.Context, c *Client) error {
		_, err := c.Instances().Patch(ctx, recordedInstance, []AttributeValue{{AttributeKey: "name", Value: "x"}})
		return err
	}},
	{"Orders.Get", 404, func(ctx context.Context, c *Client) error { _, err := c.Orders().Get(ctx, recordedOrder); return err }},
	{"Orders.List", 400, func(ctx context.Context, c *Client) error {
		_, err := c.Orders().List(ctx, OrderFilter{}, PageRequest{})
		return err
	}},
	{"Orders.Changes", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Orders().Changes(ctx, recordedOrder)
		return err
	}},
	{"Orders.ByIdempotencyKey", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Orders().ByIdempotencyKey(ctx, uuid.New())
		return err
	}},
	{"Plans.Get", 503, func(ctx context.Context, c *Client) error { _, err := c.Plans().Get(ctx, uuid.New()); return err }},
	{"Plans.List", 503, func(ctx context.Context, c *Client) error { _, err := c.Plans().List(ctx, PageRequest{}); return err }},
	{"Plans.Edit", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Plans().Edit(ctx, uuid.New(), PlanEdit{})
		return err
	}},
	{"Plans.Delete", 503, func(ctx context.Context, c *Client) error { return c.Plans().Delete(ctx, uuid.New()) }},
	{"Plans.Check", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Plans().Check(ctx, PlanCheckRequest{})
		return err
	}},
	{"Products.List", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Products().List(ctx, PageRequest{})
		return err
	}},
	{"Products.Get", 503, func(ctx context.Context, c *Client) error { _, err := c.Products().Get(ctx, "network"); return err }},
	{"Products.Combinations", 503, func(ctx context.Context, c *Client) error {
		_, err := c.Products().Combinations(ctx, CombinationRequest{}, PageRequest{})
		return err
	}},
	{"Products.Locations", 422, func(ctx context.Context, c *Client) error { _, err := c.Products().Locations(ctx); return err }},
	{"Products.Templates", 422, func(ctx context.Context, c *Client) error { _, err := c.Products().Templates(ctx, "", ""); return err }},
	{"Presets.List", 502, func(ctx context.Context, c *Client) error {
		_, err := c.Presets().List(ctx, PresetFilter{}, PageRequest{})
		return err
	}},
	{"Presets.Get", 502, func(ctx context.Context, c *Client) error { _, err := c.Presets().Get(ctx, uuid.New()); return err }},
	{"Presets.Update", 502, func(ctx context.Context, c *Client) error {
		_, err := c.Presets().Update(ctx, uuid.New(), PresetIdentity{})
		return err
	}},
	{"Presets.Delete", 502, func(ctx context.Context, c *Client) error { return c.Presets().Delete(ctx, uuid.New()) }},
}

// TestParseAnswer_UnreadableErrorIsAPIError: an error answer whose body is
// not the JSON its operation declares (a gateway or proxy page labelled
// JSON) is the plain *APIError with its status and body preview on every
// call that goes through parseAnswer, never a *DecodeError.
func TestParseAnswer_UnreadableErrorIsAPIError(t *testing.T) {
	ctx := context.Background()
	for _, tc := range answerCalls {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			var calls int
			f.setHandler(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("<html>gateway page</html>"))
			})
			err := tc.call(ctx, c)
			var apiErr *APIError
			var de *DecodeError
			if calls == 0 || !errors.As(err, &apiErr) || errors.As(err, &de) ||
				apiErr.StatusCode != tc.status || !strings.Contains(apiErr.BodyPreview, "gateway page") {
				t.Errorf("calls %d, err %v", calls, err)
			}
		})
	}
}

// TestParseAnswer_SentinelsKept: the sentinels joined to a 404 or 409 still
// match when the body is unreadable.
func TestParseAnswer_SentinelsKept(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		status int
		want   error
		call   func(*Client) error
	}{
		{"Instances.Get", 404, ErrInstanceGone, func(c *Client) error { _, err := c.Instances().Get(ctx, recordedInstance); return err }},
		{"Instances.Operations", 404, ErrInstanceGone, func(c *Client) error {
			_, err := c.Instances().Operations(ctx, recordedInstance)
			return err
		}},
		{"Instances.Patch", 404, ErrInstanceGone, func(c *Client) error {
			_, err := c.Instances().Patch(ctx, recordedInstance, []AttributeValue{{AttributeKey: "name", Value: "x"}})
			return err
		}},
		{"Orders.Get", 404, ErrOrderNotFound, func(c *Client) error { _, err := c.Orders().Get(ctx, recordedOrder); return err }},
		{"Orders.Changes", 404, ErrOrderNotFound, func(c *Client) error { _, err := c.Orders().Changes(ctx, recordedOrder); return err }},
		{"Orders.ByIdempotencyKey", 404, ErrOrderNotFound, func(c *Client) error {
			_, err := c.Orders().ByIdempotencyKey(ctx, uuid.New())
			return err
		}},
		{"Plans.Get", 404, ErrPlanGone, func(c *Client) error { _, err := c.Plans().Get(ctx, uuid.New()); return err }},
		{"Plans.Edit", 409, ErrPlanStale, func(c *Client) error { _, err := c.Plans().Edit(ctx, uuid.New(), PlanEdit{}); return err }},
		{"Plans.Delete", 404, ErrPlanGone, func(c *Client) error { return c.Plans().Delete(ctx, uuid.New()) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			f.setHandler(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("<html>not here</html>"))
			})
			var apiErr *APIError
			if err := tc.call(c); !errors.Is(err, tc.want) || !errors.As(err, &apiErr) || apiErr.StatusCode != tc.status {
				t.Errorf("err %v", err)
			}
		})
	}
}

// stubAnswer is a raw answer for parseAnswer.
type stubAnswer struct {
	status            int
	contentType, body string
}

func (a stubAnswer) send() (*http.Response, error) {
	u, _ := url.Parse("https://api.example/external/v2/presets")
	return &http.Response{
		StatusCode: a.status,
		Header:     http.Header{"Content-Type": {a.contentType}, "Retry-After": {"7"}},
		Body:       io.NopCloser(strings.NewReader(a.body)),
		Request:    &http.Request{Method: http.MethodGet, URL: u},
	}, nil
}

// TestParseAnswer_Helper covers the helper on its own, with the 502 that
// preset declares as JSON (and broker main declares on every operation).
func TestParseAnswer_Helper(t *testing.T) {
	var apiErr *APIError
	var de *DecodeError

	r, err := parseAnswer("Presets.List", stubAnswer{502, "application/json", "<html>bad gateway</html>"}.send, preset.ParseListPresetsResponse)
	if err != nil || r.JSON502 != nil || r.StatusCode() != 502 || string(r.Body) != "<html>bad gateway</html>" {
		t.Fatalf("502 page: %+v, %v", r, err)
	}
	if r.HTTPResponse.Header.Get("Retry-After") != "7" {
		t.Errorf("headers lost: %v", r.HTTPResponse.Header)
	}
	if err := NewAPIError(r.HTTPResponse, r.Body); err.StatusCode != 502 || err.Path != "/external/v2/presets" || err.RetryAfter == 0 {
		t.Errorf("api error %+v", err)
	}

	r, err = parseAnswer("Presets.List", stubAnswer{502, "application/json", `{"code":"BAD_GATEWAY","message":"upstream"}`}.send, preset.ParseListPresetsResponse)
	if err != nil || r.JSON502 == nil {
		t.Errorf("502 envelope: %+v, %v", r, err)
	}

	if _, err := parseAnswer("Presets.List", stubAnswer{200, "application/json", "<html>"}.send, preset.ParseListPresetsResponse); !errors.As(err, &de) || de.Op != "Presets.List" {
		t.Errorf("unreadable 200: %v", err)
	}

	sendErr := errors.New("dial refused")
	if _, err := parseAnswer("Products.List", func() (*http.Response, error) { return nil, sendErr }, broker.ParseGetProductsResponse); !errors.Is(err, sendErr) || errors.As(err, &apiErr) {
		t.Errorf("send error: %v", err)
	}

	cut := func() (*http.Response, error) {
		resp, _ := stubAnswer{200, "application/json", ""}.send()
		resp.Body = io.NopCloser(io.MultiReader(strings.NewReader("{"), errReader{io.ErrUnexpectedEOF}))
		return resp, nil
	}
	if _, err := parseAnswer("Products.List", cut, broker.ParseGetProductsResponse); !errors.As(err, &de) {
		t.Errorf("cut body: %v", err)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }
