package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
)

type Page[T any] struct {
	Items         []T
	NextPageToken string
}

func cursorArgs(c *pagination.Cursor) (at pgtype.Timestamptz, id pgtype.Text, err error) {
	if c == nil {
		return at, id, nil
	}
	t, perr := time.Parse(time.RFC3339Nano, c.CreatedAt)
	if perr != nil {
		return at, id, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", perr)
	}
	return ts(t), text(c.ID), nil
}

func pageArgs(pageToken string, pageSize int) (pgtype.Timestamptz, pgtype.Text, int, error) {
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.Text{}, 0, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	at, id, err := cursorArgs(cur)
	return at, id, pagination.PageSize(pageSize), err
}

func pageLimit(size int) int32 {
	return int32(size + 1) //nolint:gosec // bounded by pagination.MaxPageSize
}

// paginate trims rows queried with size+1 and encodes the next cursor when more rows exist.
func paginate[T any](rows []T, size int, key func(T) (time.Time, string)) ([]T, string) {
	if len(rows) <= size {
		return rows, ""
	}
	rows = rows[:size]
	at, id := key(rows[size-1])
	return rows, pagination.Encode(pagination.Cursor{CreatedAt: at.UTC().Format(time.RFC3339Nano), ID: id})
}

func mapRows[A, B any](rows []A, fn func(A) B) []B {
	out := make([]B, len(rows))
	for i, r := range rows {
		out[i] = fn(r)
	}
	return out
}

func mapRowsErr[A, B any](rows []A, fn func(A) (B, error)) ([]B, error) {
	out := make([]B, len(rows))
	for i, r := range rows {
		var err error
		if out[i], err = fn(r); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func buildPage[Row, View any](rows []Row, size int, key func(Row) (time.Time, string), view func(Row) View) Page[View] {
	rows, next := paginate(rows, size, key)
	return Page[View]{Items: mapRows(rows, view), NextPageToken: next}
}

func buildPageErr[Row, View any](rows []Row, size int, key func(Row) (time.Time, string), view func(Row) (View, error)) (Page[View], error) {
	rows, next := paginate(rows, size, key)
	items, err := mapRowsErr(rows, view)
	if err != nil {
		return Page[View]{}, err
	}
	return Page[View]{Items: items, NextPageToken: next}, nil
}
