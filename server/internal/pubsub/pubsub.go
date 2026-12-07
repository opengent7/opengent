package pubsub

import "context"

// 通道在 ctx 取消、消费过慢或后端断连时关闭，调用方应断开让客户端按 Last-Event-ID 重连续传。
type Bus interface {
	Subscribe(ctx context.Context, channel string) (<-chan []byte, error)
}
