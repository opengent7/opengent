package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

type fakeDockerAPI struct {
	mu       sync.Mutex
	requests []*http.Request
}

func (f *fakeDockerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/containers/") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"message":"not found"}`))
}

func newFakeProvider(t *testing.T) (*Provider, *fakeDockerAPI) {
	t.Helper()
	api := &fakeDockerAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.48"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return &Provider{cli: cli}, api
}

func TestCleanupBuildRemovesAnonymousVolumes(t *testing.T) {
	p, api := newFakeProvider(t)
	if err := p.CleanupBuild(context.Background(), "cib_x"); err != nil {
		t.Fatal(err)
	}
	removed := map[string]bool{}
	for _, r := range api.requests {
		if r.Method != http.MethodDelete || !strings.Contains(r.URL.Path, "/containers/") {
			continue
		}
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		removed[name] = true
		if q := r.URL.Query(); q.Get("v") != "1" || q.Get("force") != "1" {
			t.Errorf("remove %s: query %q, want force=1 and v=1", name, r.URL.RawQuery)
		}
	}
	for _, want := range []string{containerName("cib_x"), smokeContainer("cib_x"), scanContainer("cib_x")} {
		if !removed[want] {
			t.Errorf("container %s was not removed (removed: %v)", want, removed)
		}
	}
}

func TestBuildAndScanOutputsAreVolumes(t *testing.T) {
	resolv := mount.Mount{Type: mount.TypeBind, Source: "/x/resolv.conf", Target: "/etc/resolv.conf", ReadOnly: true}
	bm := buildMounts([]mount.Mount{resolv})
	if len(bm) != 2 || bm[0] != (mount.Mount{Type: mount.TypeVolume, Target: "/home/user/out"}) || bm[1] != resolv {
		t.Fatalf("build mounts: %+v", bm)
	}
	if !strings.Contains(strings.Join(buildCmd(BuildSpec{}), " "), "--output type=oci,dest="+buildOutputDir+"/image.tar") {
		t.Fatalf("BuildKit must write into the output volume: %v", buildCmd(BuildSpec{}))
	}
	sm := scanMounts("opengent-trivy-db-a", "opengent-trivy-java-db-b")
	if len(sm) != 3 || sm[0] != (mount.Mount{Type: mount.TypeVolume, Target: "/scan"}) {
		t.Fatalf("scan mounts: %+v", sm)
	}
	for _, m := range sm[1:] {
		if m.Source == "" || !m.ReadOnly {
			t.Errorf("vulnerability database mounts must be named and read-only: %+v", m)
		}
	}
	if !strings.Contains(strings.Join(TrivyArgs(0, false), " "), "/scan/report.json") {
		t.Fatalf("Trivy must write the report into the scan volume: %v", TrivyArgs(0, false))
	}
	if got := scanMounts("db", ""); len(got) != 2 {
		t.Fatalf("without a Java database: %+v", got)
	}
}
