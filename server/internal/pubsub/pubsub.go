package pubsub

import "context"

type Bus interface {
	Subscribe(ctx context.Context, channel string) (<-chan []byte, error)
}

type Publisher interface {
	Publish(ctx context.Context, channel, payload string) error
}

type PubSub interface {
	Bus
	Publisher
}
