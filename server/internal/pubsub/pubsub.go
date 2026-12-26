package pubsub

import (
	"context"
	"errors"
)

var ErrBusClosed = errors.New("bus is closed")

type Bus interface {
	Subscribe(ctx context.Context, channel string) (<-chan []byte, error)
}

type Subscription interface {
	Events() <-chan []byte
	Alive() bool
}

type LiveBus interface {
	SubscribeLive(ctx context.Context, channel string) (Subscription, error)
}

type Publisher interface {
	Publish(ctx context.Context, channel, payload string) error
}

type PubSub interface {
	Bus
	Publisher
}
