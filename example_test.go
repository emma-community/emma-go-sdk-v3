package emma_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// The quickstart: a client from EMMA_CLIENT_ID, EMMA_CLIENT_SECRET and
// EMMA_API_URL, its scope, and the product catalogue. It has no Output
// comment, so `go test` compiles it but never runs it.
func Example() {
	if err := quickstart(context.Background()); err != nil {
		log.Fatal(err)
	}
}

func quickstart(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	c, err := emma.New(ctx, emma.WithUserAgent("my-tool/1.0"))
	if err != nil {
		return err
	}
	scope, err := c.Scope(ctx)
	if err != nil {
		return err
	}
	fmt.Println("project", scope.ProjectID, "at", scope.PermissionLevel)

	for p, err := range c.Products().All(ctx) {
		if err != nil {
			return err
		}
		fmt.Println(p.ProductKey)
	}
	return nil
}

// Order a saved plan and wait for it. Needs MANAGE. Compiled, never run.
func ExampleOrdersService_Create() {
	if err := orderPlan(context.Background()); err != nil {
		log.Fatal(err)
	}
}

func orderPlan(ctx context.Context) error {
	c, err := emma.New(ctx, emma.WithContour("dev"))
	if err != nil {
		return err
	}
	plan, err := c.Plans().Create(ctx, emma.PlanRequest{ /* name and product lines */ })
	if err != nil {
		return err
	}
	if !plan.IsExecutable || plan.ProjectionToken == nil {
		return errors.New("the plan cannot be ordered yet")
	}
	order, err := c.Orders().Create(ctx, plan.PlanId, *plan.ProjectionToken)
	if pe := (*emma.PlacementError)(nil); errors.As(err, &pe) {
		return fmt.Errorf("outcome unsettled, replay key %s with emma.WithIdempotencyKey: %w", pe.IdempotencyKey, err)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	st, err := c.Orders().Wait(ctx, order.OrderId, emma.WaitOptions{})
	if err != nil {
		return err
	}
	fmt.Println("order", order.OrderId, st.Status)
	return nil
}
