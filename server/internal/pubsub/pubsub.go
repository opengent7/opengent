package pubsub

import "context"

type Bus interface {
	Subscribe(ctx context.Context, channel string) (<-chan []byte, error)
}
