package opengent

import (
	"context"
	"iter"
)

// Paginate 逐项遍历游标分页的列表接口，自动跟随 next_page_token（AGENTS.md §3.3）。fetch 取一页，返回该页的项与下一页的
// 令牌（没有下一页时为 nil 或空）。出错时产出 (零值, err) 并结束。
//
//	for inst, err := range opengent.Paginate(ctx, func(ctx context.Context, token *string) ([]gen.Instance, *string, error) {
//		page, err := c.Instances.List(ctx, &gen.ListInstancesParams{PageToken: token})
//		if err != nil {
//			return nil, nil, err
//		}
//		return page.Items, page.NextPageToken, nil
//	}) { … }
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

// Collect 读取全部分页结果（数据量大时用 Paginate 逐项处理）。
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
