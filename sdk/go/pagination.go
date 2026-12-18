package opengent

import (
	"context"
	"iter"
)

func Paginate[T any](ctx context.Context, fetch func(ctx context.Context, pageToken *string) ([]T, *string, error)) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var token *string
		for {
			items, next, err := fetch(ctx, token)
			if err != nil {
				var zero T
				yield(zero, err)
				return
			}
			for _, it := range items {
				if !yield(it, nil) {
					return
				}
			}
			if next == nil || *next == "" {
				return
			}
			token = next
		}
	}
}

func Collect[T any](ctx context.Context, fetch func(ctx context.Context, pageToken *string) ([]T, *string, error)) ([]T, error) {
	var out []T
	for it, err := range Paginate(ctx, fetch) {
		if err != nil {
			return out, err
		}
		out = append(out, it)
	}
	return out, nil
}
