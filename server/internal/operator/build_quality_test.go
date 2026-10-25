package operator

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

type failingBuildStatusCluster struct {
	*fakeBuildCluster
	message string
}

func (c failingBuildStatusCluster) Get(context.Context, string) (*v1alpha1.ImageBuild, error) {
	return &v1alpha1.ImageBuild{Status: v1alpha1.ImageBuildStatus{
		Phase: domain.BuildFailed, Code: domain.BuildErrPrepareFailed, Message: c.message,
	}}, nil
}

func TestBuildFailureStatusRedactsRegistryToken(t *testing.T) {
	f := newBuildFixture("ok", nil)
	m := runImageBuild()
	f.agent.builds.opts.Cluster = failingBuildStatusCluster{fakeBuildCluster: f.cluster, message: "registry rejected " + m.BaseAuth.Token}
	f.agent.runBuild(context.Background(), m)
	st := f.rec.finalBuild(t)
	if st.GetErrorCode() != domain.BuildErrPrepareFailed {
		t.Fatalf("error code = %q", st.GetErrorCode())
	}
	if strings.Contains(st.GetMessage(), m.BaseAuth.Token) || !strings.Contains(st.GetMessage(), "[redacted]") {
		t.Fatalf("unsanitized failure message: %q", st.GetMessage())
	}
}

type blockedBuildLogCluster struct {
	*fakeBuildCluster
	started  chan struct{}
	stopping chan struct{}
	release  chan struct{}
}

func (c *blockedBuildLogCluster) Pod(ctx context.Context, _ string) (*corev1.Pod, error) {
	close(c.started)
	<-ctx.Done()
	close(c.stopping)
	<-c.release
	return nil, ctx.Err()
}

func TestExecuteBuildWaitsForLogsOnCancellation(t *testing.T) {
	f := newBuildFixture("stuck", nil)
	c := &blockedBuildLogCluster{
		fakeBuildCluster: f.cluster, started: make(chan struct{}), stopping: make(chan struct{}), release: make(chan struct{}),
	}
	f.agent.builds.opts.Cluster = c
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.agent.executeBuild(ctx, runImageBuild(), io.Discard)
		done <- err
	}()
	defer close(c.release)
	select {
	case <-c.started:
	case <-time.After(5 * time.Second):
		t.Fatal("log reader did not start")
	}
	cancel()
	select {
	case <-c.stopping:
	case <-time.After(5 * time.Second):
		t.Fatal("log reader was not cancelled")
	}
	select {
	case err := <-done:
		t.Fatalf("build returned before log reader stopped: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	// 释放后仍要等待返回，防止测试结束时留下执行中的 goroutine。
	c.release <- struct{}{}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("execute error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("build did not finish after logs stopped")
	}
}
