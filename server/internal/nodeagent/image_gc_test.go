package nodeagent

import (
	"context"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// TestNodeSettingsApplyImageGC：控制面下发的节点设置（第 78 项）转换为回收阈值并交给 Provider；负值按默认值（0）处理；没有
// 设置应用函数或没有回收阈值时忽略。
func TestNodeSettingsApplyImageGC(t *testing.T) {
	a := New(newFake(), "test", quiet)
	msg := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_NodeSettings{NodeSettings: &tunnelv1.NodeSettings{
		Version: "v1", ImageGc: &tunnelv1.NodeImageGC{MinIdleSeconds: 1800, MaxIdleSeconds: 48 * 3600, MaxCacheBytes: 50 << 30, RootfsUnreferencedSeconds: -5},
	}}}
	a.HandleControl(context.Background(), msg) // 没有应用函数：忽略，不报错
	var got []ImageGCPolicy
	a.SetImageGC(func(p ImageGCPolicy) { got = append(got, p) })
	a.HandleControl(context.Background(), msg)
	want := ImageGCPolicy{MinIdle: 30 * time.Minute, MaxIdle: 48 * time.Hour, MaxCacheBytes: 50 << 30}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("applied %+v, want %+v", got, want)
	}
	a.HandleControl(context.Background(), &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_NodeSettings{NodeSettings: &tunnelv1.NodeSettings{Version: "v2"}}})
	if len(got) != 1 {
		t.Fatalf("settings without image_gc must be ignored: %+v", got)
	}
}
