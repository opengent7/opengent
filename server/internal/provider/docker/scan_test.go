package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

func TestWaitContainerCancelsDockerRequests(t *testing.T) {
	for _, failure := range []string{"cancellation", "wait headers", "wait error", "exit with stalled logs"} {
		t.Run(failure, func(t *testing.T) {
			logsStarted := make(chan struct{})
			logsClosed := make(chan struct{})
			waitStarted := make(chan struct{})
			waitClosed := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/logs"):
					defer close(logsClosed)
					w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
					w.WriteHeader(http.StatusOK)
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Error(err)
						return
					}
					close(logsStarted)
					<-r.Context().Done()
				case strings.HasSuffix(r.URL.Path, "/wait"):
					defer close(waitClosed)
					<-logsStarted
					close(waitStarted)
					if failure == "wait headers" {
						<-r.Context().Done()
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if failure == "wait error" {
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = io.WriteString(w, `{"message":"wait failed"}`)
						return
					}
					if failure == "exit with stalled logs" {
						_, _ = io.WriteString(w, `{"StatusCode":0}`)
						return
					}
					w.WriteHeader(http.StatusOK)
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Error(err)
						return
					}
					<-r.Context().Done()
				case strings.HasSuffix(r.URL.Path, "/kill"):
					// Kill 失败时 Docker 日志仍可能保持打开，退出必须由 context 保证。
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, `{"message":"kill failed"}`)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)
			cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.48"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cli.Close() })
			p := &Provider{cli: cli}
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			done := make(chan error, 1)
			go func() {
				_, err := p.waitContainer(ctx, "test", io.Discard)
				done <- err
			}()
			select {
			case <-waitStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("Docker wait did not start")
			}
			if failure != "wait error" {
				if failure == "exit with stalled logs" {
					select {
					case <-waitClosed:
					case <-time.After(5 * time.Second):
						t.Fatal("Docker wait did not return the exit status")
					}
				}
				cancel()
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("expected wait failure")
				}
				if failure != "wait error" && !errors.Is(err, context.Canceled) {
					t.Fatalf("want canceled, got %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("wait remained blocked after cancellation or wait failure")
			}
			for _, closed := range []<-chan struct{}{logsClosed, waitClosed} {
				select {
				case <-closed:
				case <-time.After(5 * time.Second):
					t.Fatal("Docker request remained open")
				}
			}
		})
	}
}

func TestRunToCompletionKeepsLogs(t *testing.T) {
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/start"):
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/logs"):
			w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
			const output = "smoke output\n"
			header := make([]byte, 8)
			header[0] = byte(stdcopy.Stdout)
			binary.BigEndian.PutUint32(header[4:], uint32(len(output)))
			if _, err := w.Write(append(header, output...)); err != nil {
				t.Error(err)
			}
		case strings.HasSuffix(r.URL.Path, "/wait"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"StatusCode":7}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})
	var logs bytes.Buffer
	exit, err := p.runToCompletion(context.Background(), "test", 5*time.Second, &logs)
	if err != nil || exit != 7 || logs.String() != "smoke output\n" {
		t.Fatalf("completion = %d, %v, logs %q", exit, err, logs.String())
	}
}
