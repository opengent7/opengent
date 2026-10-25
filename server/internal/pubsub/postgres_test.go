package pubsub

import (
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresCloseConcurrentWithFirstSubscription(t *testing.T) {
	// 不启动数据库：连接按需建立，关闭 Bus 必须取消等待连接的监听者。
	pool, err := pgxpool.New(t.Context(), "postgres://localhost:1/test?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for range 100 {
		bus := NewPostgres(pool, logger)
		var workers sync.WaitGroup
		start := make(chan struct{})
		var events <-chan []byte
		workers.Go(func() {
			<-start
			var subscribeErr error
			events, subscribeErr = bus.Subscribe(t.Context(), "events")
			if subscribeErr != nil && bus.ctx.Err() == nil {
				t.Errorf("subscribe: %v", subscribeErr)
			}
		})
		workers.Go(func() {
			<-start
			bus.Close()
		})
		close(start)
		workers.Wait()
		if events != nil {
			select {
			case _, ok := <-events:
				if ok {
					t.Fatal("received event after bus closed")
				}
			default:
				t.Fatal("Close returned before closing the subscription")
			}
		}
	}
}
