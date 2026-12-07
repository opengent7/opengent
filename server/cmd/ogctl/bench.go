package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// 客户端总耗时用本机时钟，阶段拆分仅用服务端时间戳相减以避免时钟偏差。
type benchSample struct {
	Trigger   string  `json:"trigger"`
	Hibernate float64 `json:"hibernate_s"`
	Wake      float64 `json:"wake_s"`
	Queue     float64 `json:"queue_s,omitempty"`
	Start     float64 `json:"start_s,omitempty"`
	FirstOK   float64 `json:"first_response_s,omitempty"`
}

func benchWake(c *client, defaultTenant string, args []string) error {
	fs := flag.NewFlagSet("bench-wake", flag.ExitOnError)
	email := fs.String("email", "", "instance owner email (password from stdin)")
	tenant := fs.String("tenant", defaultTenant, "tenant ID")
	instance := fs.String("instance", "", "running instance owned by --email")
	samples := fs.Int("samples", 20, "samples per trigger")
	trigger := fs.String("trigger", "both", "wake trigger: access (gateway request), api (:wake) or both")
	path := fs.String("path", "/", "path requested through the gateway; any 2xx counts as ready")
	out := fs.String("json", "", "write the samples and summary to this file")
	_ = fs.Parse(args)
	if *email == "" || *tenant == "" || *instance == "" {
		return errors.New("--email, --tenant and --instance are required")
	}
	password, err := readSecret()
	if err != nil {
		return err
	}
	b := &bencher{c: c, email: *email, password: password, tenant: *tenant, id: *instance, path: *path}
	return runBench(b, *samples, *trigger, *out)
}

func runBench(b *bencher, samples int, trigger, out string) error {
	if err := b.connect(); err != nil {
		return err
	}
	var triggers []string
	switch trigger {
	case "both":
		triggers = []string{"access", "api"}
	case "access", "api":
		triggers = []string{trigger}
	default:
		return fmt.Errorf("unknown trigger %q", trigger)
	}
	var all []benchSample
	for _, t := range triggers {
		for i := range samples {
			s, err := b.sample(t)
			if err != nil {
				return fmt.Errorf("%s sample %d: %w", t, i+1, err)
			}
			all = append(all, s)
			step("%s %2d/%d: hibernate %.1fs, wake %.1fs%s", t, i+1, samples, s.Hibernate, s.Wake, s.breakdown())
			time.Sleep(2 * time.Second)
		}
	}
	summary := summarize(all)
	fmt.Println(summary.table())
	if out != "" {
		raw, _ := json.MarshalIndent(map[string]any{"samples": all, "summary": summary}, "", "  ")
		if err := os.WriteFile(out, raw, 0o644); err != nil { //nolint:gosec // 测试结果，不含凭据
			return err
		}
	}
	return nil
}

func (s benchSample) breakdown() string {
	if s.Trigger != "api" {
		return ""
	}
	return fmt.Sprintf(" (queue %.1fs, start→ready %.1fs, first response %.1fs)", s.Queue, s.Start, s.FirstOK)
}

type bencher struct {
	c                      *client
	email, password        string
	tenant, id, path, host string
	token, cookie          string
	tokenAt                time.Time
}

func (b *bencher) auth() (opt, error) {
	if b.token == "" || time.Since(b.tokenAt) > 5*time.Minute {
		t, err := b.c.login(b.email, b.password)
		if err != nil {
			return nil, err
		}
		b.token, b.tokenAt = t, time.Now()
	}
	return as(b.token, b.tenant), nil
}

func (b *bencher) connect() error {
	a, err := b.auth()
	if err != nil {
		return err
	}
	r := b.c.call(http.MethodPost, "/instances/"+b.id+":connect", nil, a)
	if err := expect("connect", r, http.StatusOK, ""); err != nil {
		return err
	}
	u, err := url.Parse(r.str("environment_url"))
	if err != nil {
		return err
	}
	b.host = u.Host
	r = b.c.call(http.MethodPost, "/instances/"+b.id+"/gateway-tickets", nil, a)
	if err := expect("gateway ticket", r, http.StatusCreated, ""); err != nil {
		return err
	}
	r = b.c.do(http.MethodGet, "/_og/session?og_ticket="+url.QueryEscape(r.str("ticket"))+"&return_to=%2F", nil, host(b.host))
	if err := expect("establish og_gw", r, http.StatusFound, ""); err != nil {
		return err
	}
	for _, ck := range (&http.Response{Header: r.header}).Cookies() {
		if ck.Name == "og_gw" {
			b.cookie = ck.Value
		}
	}
	if b.cookie == "" {
		return errors.New("og_gw cookie was not set")
	}
	return b.untilReady(time.Now(), 2*time.Minute)
}

func (b *bencher) untilReady(since time.Time, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		r := b.c.do(http.MethodGet, b.path, nil, host(b.host), header("Cookie", "og_gw="+b.cookie))
		if r.err == nil && r.status >= 200 && r.status < 300 {
			return nil
		}
		last = fmt.Sprintf("HTTP %d %s %v", r.status, r.code(), r.err)
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("gateway not ready %s after trigger (last: %s)", time.Since(since).Round(time.Second), last)
}

func (b *bencher) state() (string, error) {
	a, err := b.auth()
	if err != nil {
		return "", err
	}
	r := b.c.call(http.MethodGet, "/instances/"+b.id, nil, a)
	if r.err != nil {
		return "", fmt.Errorf("get instance: %w", r.err)
	}
	if r.status != http.StatusOK {
		return "", fmt.Errorf("get instance: HTTP %d", r.status)
	}
	return r.str("state"), nil
}

func (b *bencher) sample(trigger string) (benchSample, error) {
	s := benchSample{Trigger: trigger}
	a, err := b.auth()
	if err != nil {
		return s, err
	}
	t0 := time.Now()
	if err := expect("hibernate", b.c.call(http.MethodPost, "/instances/"+b.id+":hibernate", nil, a), http.StatusAccepted, ""); err != nil {
		return s, err
	}
	for {
		st, err := b.state()
		if err != nil {
			return s, err
		}
		if st == "hibernated" {
			break
		}
		if st == "failed" || time.Since(t0) > 3*time.Minute {
			return s, fmt.Errorf("hibernate ended in state %s after %s", st, time.Since(t0).Round(time.Second))
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.Hibernate = time.Since(t0).Seconds()

	t1 := time.Now()
	var opID string
	if trigger == "api" {
		a, err := b.auth()
		if err != nil {
			return s, err
		}
		r := b.c.call(http.MethodPost, "/instances/"+b.id+":wake", nil, a)
		if err := expect("wake", r, http.StatusAccepted, ""); err != nil {
			return s, err
		}
		op, _ := r.body["operation"].(map[string]any)
		opID, _ = op["id"].(string)
	}
	if err := b.untilReady(t1, 3*time.Minute); err != nil {
		return s, err
	}
	s.Wake = time.Since(t1).Seconds()
	if opID != "" {
		a, err := b.auth()
		if err != nil {
			return s, err
		}
		r := b.c.call(http.MethodGet, "/operations/"+opID, nil, a)
		created, e1 := time.Parse(time.RFC3339Nano, r.str("created_at"))
		started, e2 := time.Parse(time.RFC3339Nano, r.str("started_at"))
		finished, e3 := time.Parse(time.RFC3339Nano, r.str("finished_at"))
		if err := errors.Join(e1, e2, e3); err != nil {
			return s, fmt.Errorf("wake operation timestamps: %w: %s", err, truncate(string(r.raw), 300))
		}
		s.Queue = started.Sub(created).Seconds()
		s.Start = finished.Sub(started).Seconds()
		s.FirstOK = math.Max(0, s.Wake-finished.Sub(created).Seconds())
	}
	return s, nil
}

type benchStats struct {
	N                   int
	P50, P95, Max, Mean float64
}

func stats(v []float64) benchStats {
	if len(v) == 0 {
		return benchStats{}
	}
	v = slices.Clone(v)
	slices.Sort(v)
	sum := 0.0
	for _, x := range v {
		sum += x
	}
	rank := func(p float64) float64 { return v[int(math.Ceil(p*float64(len(v))))-1] }
	return benchStats{N: len(v), P50: rank(0.5), P95: rank(0.95), Max: v[len(v)-1], Mean: sum / float64(len(v))}
}

type benchSummary map[string]benchStats

func summarize(samples []benchSample) benchSummary {
	cols := map[string][]float64{}
	for _, s := range samples {
		cols["hibernate"] = append(cols["hibernate"], s.Hibernate)
		cols["wake ("+s.Trigger+")"] = append(cols["wake ("+s.Trigger+")"], s.Wake)
		if s.Trigger == "api" {
			cols["  queue"] = append(cols["  queue"], s.Queue)
			cols["  start→ready"] = append(cols["  start→ready"], s.Start)
			cols["  first response"] = append(cols["  first response"], s.FirstOK)
		}
	}
	out := benchSummary{}
	for k, v := range cols {
		out[k] = stats(v)
	}
	return out
}

func (s benchSummary) table() string {
	order := []string{"hibernate", "wake (access)", "wake (api)", "  queue", "  start→ready", "  first response"}
	var b strings.Builder
	fmt.Fprintf(&b, "%-18s %4s %7s %7s %7s %7s\n", "", "n", "p50", "p95", "max", "mean")
	for _, k := range order {
		if st, ok := s[k]; ok {
			fmt.Fprintf(&b, "%-18s %4d %6.1fs %6.1fs %6.1fs %6.1fs\n", k, st.N, st.P50, st.P95, st.Max, st.Mean)
		}
	}
	return b.String()
}
