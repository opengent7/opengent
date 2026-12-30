package eval

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func projectRecordedFixtureRow(f sqlc.EvalRecordedFixture) sqlc.ListEvalRecordedFixturesBySuiteRow {
	return sqlc.ListEvalRecordedFixturesBySuiteRow{
		ID:                 f.ID,
		TenantID:           f.TenantID,
		SuiteID:            f.SuiteID,
		SourceTrialID:      f.SourceTrialID,
		SourceKind:         f.SourceKind,
		Name:               f.Name,
		SecretScanStatus:   f.SecretScanStatus,
		SecretScanFindings: f.SecretScanFindings,
		ApprovedBy:         f.ApprovedBy,
		ApprovedAt:         f.ApprovedAt,
		FixtureDigest:      f.FixtureDigest,
		CreatedBy:          f.CreatedBy,
		CreatedAt:          f.CreatedAt,
		UpdatedAt:          f.UpdatedAt,
	}
}

func sampleRealisticRecordedFixture(base time.Time, id string, encSize int) sqlc.EvalRecordedFixture {
	findingsRaw, _ := json.Marshal([]SecretScanFinding{
		{Rule: "openai_key", TurnIndex: 2, Field: "request_body"},
	})
	return sqlc.EvalRecordedFixture{
		ID:                 id,
		TenantID:           "ten_1",
		SuiteID:            "evs_1",
		SourceTrialID:      "evt_1",
		SourceKind:         FixtureSourceEvalTrial,
		Name:               "Production Replay Fixture",
		SecretScanStatus:   SecretScanClean,
		SecretScanFindings: findingsRaw,
		ApprovedBy:         "usr_reviewer",
		ApprovedAt:         pgtype.Timestamptz{Time: base.Add(-5 * time.Minute), Valid: true},
		FixtureDigest:      "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		EncryptedFixture:   bytes.Repeat([]byte("f"), encSize),
		CreatedBy:          "usr_admin",
		CreatedAt:          pgtype.Timestamptz{Time: base, Valid: true},
		UpdatedAt:          pgtype.Timestamptz{Time: base.Add(time.Minute), Valid: true},
	}
}

func TestRecordedFixtureListRowParity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	cases := []sqlc.EvalRecordedFixture{
		sampleRealisticRecordedFixture(now, "evf_full", 64*1024),
		{
			ID:                 "evf_minimal",
			TenantID:           "ten_1",
			SuiteID:            "evs_1",
			SourceTrialID:      "evt_2",
			SourceKind:         FixtureSourceEvalTrial,
			Name:               "Blocked Fixture",
			SecretScanStatus:   SecretScanBlocked,
			SecretScanFindings: []byte(`[]`),
			EncryptedFixture:   bytes.Repeat([]byte("z"), 64*1024),
			CreatedBy:          "usr_admin",
			CreatedAt:          pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
			UpdatedAt:          pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
		},
	}

	for _, full := range cases {
		want := mapRecordedFixtureRow(full)
		got := mapRecordedFixtureListRow(projectRecordedFixtureRow(full))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("mapRecordedFixtureListRow(%s) diverged from mapRecordedFixtureRow:\ngot =%+v\nwant=%+v", full.ID, got, want)
		}
	}
}

type fixtureWireCloningRows[T any] struct {
	pgx.Rows
	rows []T
	idx  int
}

func (r *fixtureWireCloningRows[T]) Close()                                       {}
func (r *fixtureWireCloningRows[T]) Err() error                                   { return nil }
func (r *fixtureWireCloningRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("") }
func (r *fixtureWireCloningRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fixtureWireCloningRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *fixtureWireCloningRows[T]) RawValues() [][]byte                          { return nil }
func (r *fixtureWireCloningRows[T]) Conn() *pgx.Conn                              { return nil }

func (r *fixtureWireCloningRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *fixtureWireCloningRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.rows[r.idx-1])
	for i := range dest {
		fv := v.Field(i)
		if bs, ok := fv.Interface().([]byte); ok && len(bs) > 0 {
			*dest[i].(*[]byte) = slices.Clone(bs)
			continue
		}
		reflect.ValueOf(dest[i]).Elem().Set(fv)
	}
	return nil
}

func fixtureStructPayloadBytes(v any) int {
	rv := reflect.ValueOf(v)
	total := 0
	for i := range rv.NumField() {
		f := rv.Field(i)
		switch val := f.Interface().(type) {
		case []byte:
			total += len(val)
		case string:
			total += len(val)
		case pgtype.Timestamptz:
			if val.Valid {
				total += 8
			}
		}
	}
	return total
}

func BenchmarkListEvalRecordedFixturesBySuiteScan(b *testing.B) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	const pageSize = 50
	wideRows := make([]sqlc.EvalRecordedFixture, pageSize)
	narrowRows := make([]sqlc.ListEvalRecordedFixturesBySuiteRow, pageSize)
	for i := range pageSize {
		wideRows[i] = sampleRealisticRecordedFixture(now.Add(time.Duration(i)*time.Second), "evf_bench", 64*1024)
		narrowRows[i] = projectRecordedFixtureRow(wideRows[i])
	}
	wideCols := reflect.TypeOf(sqlc.EvalRecordedFixture{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListEvalRecordedFixturesBySuiteRow{}).NumField()
	wideBytes := fixtureStructPayloadBytes(wideRows[0])
	narrowBytes := fixtureStructPayloadBytes(narrowRows[0])

	b.Run("WideSelect_15cols_64KB_encrypted_fixture", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &fixtureWireCloningRows[sqlc.EvalRecordedFixture]{rows: wideRows}
			out := make([]RecordedFixture, 0, pageSize)
			for rows.Next() {
				var row sqlc.EvalRecordedFixture
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.SuiteID, &row.SourceTrialID, &row.SourceKind,
					&row.Name, &row.SecretScanStatus, &row.SecretScanFindings, &row.ApprovedBy,
					&row.ApprovedAt, &row.FixtureDigest, &row.EncryptedFixture, &row.CreatedBy,
					&row.CreatedAt, &row.UpdatedAt,
				)
				out = append(out, mapRecordedFixtureRow(row))
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})

	b.Run("NarrowProjection_14cols", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &fixtureWireCloningRows[sqlc.ListEvalRecordedFixturesBySuiteRow]{rows: narrowRows}
			out := make([]RecordedFixture, 0, pageSize)
			for rows.Next() {
				var row sqlc.ListEvalRecordedFixturesBySuiteRow
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.SuiteID, &row.SourceTrialID, &row.SourceKind,
					&row.Name, &row.SecretScanStatus, &row.SecretScanFindings, &row.ApprovedBy,
					&row.ApprovedAt, &row.FixtureDigest, &row.CreatedBy, &row.CreatedAt, &row.UpdatedAt,
				)
				out = append(out, mapRecordedFixtureListRow(row))
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})
}
