package emma

import (
	"context"
	"iter"
	"net/http"
)

// PageRequest selects one page of a paged list. The zero value asks for the
// first page at the server's default size.
type PageRequest struct {
	// Page is the 0-based page index.
	Page int
	// Size is the number of elements per page; 0 leaves it to the server.
	Size int
	// Sort orders the rows, each entry "field" or "field,desc".
	Sort []string
}

// allPageSize is the page size the All iterators ask for.
const allPageSize = 100

// maxPages stops an iterator that the server keeps answering with full pages
// that never say they are the last.
const maxPages = 10_000

// params returns the generated client's page, size and sort query values.
func (p PageRequest) params() (page, size *int, sort *[]string) {
	page = &p.Page
	if p.Size > 0 {
		size = &p.Size
	}
	if len(p.Sort) > 0 {
		sort = &p.Sort
	}
	return page, size, sort
}

// pageInfo is what an iterator needs from a page to know whether it is the
// last one.
type pageInfo struct {
	last       *bool
	number     int
	totalPages int
	n          int
}

func (p pageInfo) isLast() bool {
	if p.last != nil {
		return *p.last
	}
	return p.n == 0 || p.number+1 >= p.totalPages
}

// all walks the pages fetch returns, from page 0, yielding each row. It stops
// after the last page, on the first error (yielded with a zero row), or when
// the consumer breaks.
func all[T any](ctx context.Context, fetch func(ctx context.Context, p PageRequest) ([]T, pageInfo, error)) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for page := 0; page < maxPages; page++ {
			rows, info, err := fetch(ctx, PageRequest{Page: page, Size: allPageSize})
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
			for _, row := range rows {
				if !yield(row, nil) {
					return
				}
			}
			if len(rows) == 0 || info.isLast() {
				return
			}
		}
	}
}

// result turns a generated call's outcome into its 2xx body, or an
// [*APIError] when the API answered anything else.
func result[T any](resp *http.Response, body []byte, v *T) (*T, error) {
	if v == nil {
		return nil, NewAPIError(resp, body)
	}
	return v, nil
}

// inScope runs call with the client's scope through [Client.InScope], so an
// incoherent-scope refusal re-resolves the project group once.
func inScope[T any](ctx context.Context, c *Client, call func(Scope) (*T, error)) (*T, error) {
	var out *T
	err := c.InScope(ctx, func(s Scope) error {
		v, err := call(s)
		out = v
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
