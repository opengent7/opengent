package docker

import (
	"reflect"
	"testing"
	"time"
)

func TestIsTenantImageRef(t *testing.T) {
	for ref, want := range map[string]bool{
		"registry.example.com/opengent/t-01jb0000000000000000000000/java-21@sha256:abc": true,
		"localhost:5000/opengent/t-01jb0000000000000000000000/java-21:r1-v1-amd64":      true,
		"registry.example.com/opengent/platform/runtime@sha256:abc":                     false,
		"busybox:1.36": false,
		"registry.example.com/opengent/t-short/java@sha256:abc": false,
	} {
		if got := IsTenantImageRef(ref); got != want {
			t.Errorf("%s: got %v, want %v", ref, got, want)
		}
	}
}

func TestSelectImagesToPrune(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	policy := ImageCachePolicy{MaxBytes: 10, MinIdle: time.Hour, MaxIdle: 7 * 24 * time.Hour}
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	tests := []struct {
		name   string
		images []CachedImage
		want   []string
	}{
		{name: "under the budget keeps everything", images: []CachedImage{{ID: "a", Size: 4, LastUsed: ago(48 * time.Hour)}, {ID: "b", Size: 4, LastUsed: ago(2 * time.Hour)}}},
		{
			name:   "over the budget removes least recently used first",
			images: []CachedImage{{ID: "new", Size: 6, LastUsed: ago(2 * time.Hour)}, {ID: "old", Size: 6, LastUsed: ago(48 * time.Hour)}},
			want:   []string{"old"},
		},
		{
			name:   "images in use are never removed and do not count",
			images: []CachedImage{{ID: "used", Size: 100, LastUsed: ago(30 * 24 * time.Hour), InUse: true}, {ID: "idle", Size: 4, LastUsed: ago(48 * time.Hour)}},
		},
		{
			name:   "recently used images are kept even over the budget",
			images: []CachedImage{{ID: "fresh", Size: 20, LastUsed: ago(10 * time.Minute)}, {ID: "older", Size: 5, LastUsed: ago(3 * time.Hour)}},
			want:   []string{"older"},
		},
		{
			name:   "unused for longer than MaxIdle is removed regardless of size",
			images: []CachedImage{{ID: "stale", Size: 1, LastUsed: ago(8 * 24 * time.Hour)}, {ID: "b", Size: 1, LastUsed: ago(2 * time.Hour)}},
			want:   []string{"stale"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SelectImagesToPrune(tc.images, now, policy); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
