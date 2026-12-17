package emma

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// htmlAsJSON answers every call with an HTML page labelled application/json,
// the shape of a gateway error page that lost its content type.
func htmlAsJSON(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("<html>"))
}

// TestDecode_EveryReadMethodTypedError: a read whose answer is not the JSON
// it says it is fails with a *DecodeError, never a bare decoder error.
func TestDecode_EveryReadMethodTypedError(t *testing.T) {
	id := uuid.New()
	calls := map[string]func(c *Client) error{
		"Client.ProviderAccounts": func(c *Client) error { _, err := c.ProviderAccounts(context.Background()); return err },
		"Instances.List": func(c *Client) error {
			_, err := c.Instances().List(context.Background(), InstanceFilter{}, PageRequest{})
			return err
		},
		"Instances.Get":        func(c *Client) error { _, err := c.Instances().Get(context.Background(), id); return err },
		"Instances.Operations": func(c *Client) error { _, err := c.Instances().Operations(context.Background(), id); return err },
		"Instances.Patch": func(c *Client) error {
			_, err := c.Instances().Patch(context.Background(), id, nil)
			return err
		},
		"Orders.Get": func(c *Client) error { _, err := c.Orders().Get(context.Background(), id); return err },
		"Orders.List": func(c *Client) error {
			_, err := c.Orders().List(context.Background(), OrderFilter{}, PageRequest{})
			return err
		},
		"Orders.Changes": func(c *Client) error { _, err := c.Orders().Changes(context.Background(), id); return err },
		"Plans.Get":      func(c *Client) error { _, err := c.Plans().Get(context.Background(), id); return err },
		"Plans.List":     func(c *Client) error { _, err := c.Plans().List(context.Background(), PageRequest{}); return err },
		"Plans.Edit": func(c *Client) error {
			_, err := c.Plans().Edit(context.Background(), id, PlanEdit{})
			return err
		},
		"Plans.Check": func(c *Client) error {
			_, err := c.Plans().Check(context.Background(), PlanCheckRequest{})
			return err
		},
		"Presets.List": func(c *Client) error {
			_, err := c.Presets().List(context.Background(), PresetFilter{}, PageRequest{})
			return err
		},
		"Presets.Get": func(c *Client) error { _, err := c.Presets().Get(context.Background(), id); return err },
		"Presets.Update": func(c *Client) error {
			_, err := c.Presets().Update(context.Background(), id, PresetIdentity{})
			return err
		},
		"Products.List": func(c *Client) error { _, err := c.Products().List(context.Background(), PageRequest{}); return err },
		"Products.Get":  func(c *Client) error { _, err := c.Products().Get(context.Background(), "network"); return err },
		"Products.Combinations": func(c *Client) error {
			_, err := c.Products().Combinations(context.Background(), CombinationRequest{}, PageRequest{})
			return err
		},
		"Products.Locations": func(c *Client) error { _, err := c.Products().Locations(context.Background()); return err },
		"Products.Templates": func(c *Client) error { _, err := c.Products().Templates(context.Background(), "", ""); return err },
		"Client.ResolveConfiguration": func(c *Client) error {
			_, err := c.ResolveConfiguration(context.Background(), ConfigurationRequest{})
			return err
		},
		"Client.ResolvePrerequisites": func(c *Client) error {
			_, err := c.ResolvePrerequisites(context.Background(), PrerequisiteRequest{})
			return err
		},
		"Client.Price":       func(c *Client) error { _, err := c.Price(context.Background(), PriceRequest{}); return err },
		"Client.CheckLimits": func(c *Client) error { _, err := c.CheckLimits(context.Background(), LimitRequest{}); return err },
	}
	for op, call := range calls {
		t.Run(op, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f, WithProjectGroup(testGroup), WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
			f.setHandler(htmlAsJSON)
			err := call(c)
			var de *DecodeError
			if !errors.As(err, &de) {
				t.Fatalf("err = %v (%T), want *DecodeError", err, err)
			}
			if de.Source != "api" || de.Op != op {
				t.Errorf("DecodeError{Source: %q, Op: %q}, want api / %s", de.Source, de.Op, op)
			}
			if !strings.Contains(err.Error(), op) {
				t.Errorf("message %q lacks the operation", err.Error())
			}
		})
	}
}

// A transport failure is not a decode failure.
func TestDecode_TransportErrorIsNotDecodeError(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithProjectGroup(testGroup), WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
	f.setHandler(hangUp)
	_, err := c.Products().Get(context.Background(), "network")
	var de *DecodeError
	if err == nil || errors.As(err, &de) {
		t.Errorf("err = %v, want a plain transport error", err)
	}
}
