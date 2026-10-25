package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEventStreamNextCancelledBacklog(t *testing.T) {
	want := Event{Seq: 1, Type: "instance.updated", Data: json.RawMessage(`{}`)}
	stream := &EventStream{backlog: []Event{want}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got, ok := stream.Next(ctx, nil, nil)
	require.False(t, ok, "cancelled reads must not deliver backlog events")
	require.Equal(t, Event{}, got)

	got, ok = stream.Next(context.Background(), nil, nil)
	require.True(t, ok)
	require.Equal(t, want, got, "cancelled reads must not consume a pending event")
}
