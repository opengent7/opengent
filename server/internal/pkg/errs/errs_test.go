package errs

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestStatusAndFrom(t *testing.T) {
	wrapped := fmt.Errorf("load instance: %w", NotFound("instance"))
	e := From(wrapped)
	if e.Code != CodeNotFound || e.Status() != http.StatusNotFound {
		t.Fatalf("got %s %d", e.Code, e.Status())
	}
	if e.Details["resource"] != "instance" {
		t.Fatalf("details lost: %v", e.Details)
	}

	internal := From(errors.New("boom"))
	if internal.Code != CodeInternal || internal.Status() != http.StatusInternalServerError {
		t.Fatalf("got %s %d", internal.Code, internal.Status())
	}
	if internal.ToBody("rid").Error.Message == "boom" {
		t.Fatal("internal cause must not leak into the response body")
	}
}

func TestUnknownCodeIs500(t *testing.T) {
	if s := New(Code("SOMETHING_NEW"), "x").Status(); s != http.StatusInternalServerError {
		t.Fatalf("got %d", s)
	}
}
