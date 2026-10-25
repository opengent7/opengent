// Package pubsub 是事件广播的抽象（AGENTS.md §3.4）。默认实现基于 PostgreSQL LISTEN/NOTIFY；
// 业务代码只依赖 Bus 接口，规模化部署时可替换为 Redis Pub/Sub 或 NATS。
package pubsub

import "context"

// Bus 订阅广播频道。返回的通道在 ctx 结束、订阅者处理过慢或与后端的连接中断时关闭；
// 订阅者应据此结束并由客户端重新连接（事件流按 Last-Event-ID 续传，不会丢失已持久化的事件）。
type Bus interface {
	// Subscribe 订阅频道；调用方用 ctx 控制订阅的存活时间。
	Subscribe(ctx context.Context, channel string) (<-chan []byte, error)
}
