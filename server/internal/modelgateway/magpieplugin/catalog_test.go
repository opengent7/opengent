package magpieplugin

import (
	"context"
	"testing"
)

func TestCatalogOfflineFallbackIsEmpty(t *testing.T) {
	c := NewCatalogClient("off", nil)
	items, remote := c.List(context.Background(), "")
	if remote {
		t.Fatalf("expected remote=false when catalog URL is off")
	}
	if len(items) != 0 {
		t.Fatalf("expected empty offline fallback catalog (D-142), got %d entries", len(items))
	}
}
