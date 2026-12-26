package oginit

import (
	"io"
	"log/slog"
	"slices"
	"testing"
)

func TestPreviewPortsStartEnv(t *testing.T) {
	t.Parallel()
	overLimit := make([]int, 33)
	for i := range overLimit {
		overLimit[i] = i + 1
	}
	for _, test := range []struct {
		name  string
		ports []int
		want  string
	}{
		{"trusted", []int{1, 3128, 65535}, "1,3128,65535"},
		{"legacy", nil, ""},
		{"empty", []int{}, ""},
		{"zero", []int{3128, 0}, ""},
		{"negative", []int{-1}, ""},
		{"overflow", []int{65536}, ""},
		{"duplicate", []int{3128, 7443, 3128}, ""},
		{"too many", overLimit, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			rt := &recordingRuntime{}
			srv := &Server{Runtime: rt, Agent: &fakeAgent{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			req := Request{
				Op:            OpStartRuntime,
				Env:           map[string]string{EnvT3ReservedPorts: "5173", "KEEP": "1"},
				ReservedPorts: test.ports,
			}
			if resp := srv.Handle(t.Context(), req); !resp.OK {
				t.Fatal(resp.Error)
			}
			got, present := rt.lastEnv[EnvT3ReservedPorts]
			if present != (test.want != "") || got != test.want || rt.lastEnv["KEEP"] != "1" {
				t.Fatalf("unexpected reserved ports %q, present=%t", got, present)
			}
			if req.Env[EnvT3ReservedPorts] != "5173" {
				t.Fatal("supervisor changed caller's environment")
			}
			spec := (&AgentExec{}).RuntimeSpec(rt.lastEnv)
			if slices.Contains(spec.Env, EnvT3ReservedPorts+"=5173") ||
				(test.want != "" && !slices.Contains(spec.Env, EnvT3ReservedPorts+"="+test.want)) {
				t.Fatal("runtime spec did not carry the supervisor's reserved ports")
			}
		})
	}
}

func TestPreviewPortsWarmRestart(t *testing.T) {
	t.Parallel()
	rt := &recordingRuntime{}
	srv := &Server{Runtime: rt, Agent: &fakeAgent{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for _, test := range []struct {
		ports []int
		warm  bool
		want  string
	}{
		{[]int{3128, 45000}, false, "3128,45000"},
		{[]int{3128, 45000}, true, "3128,45000"},
		{[]int{3128, 45001}, false, "3128,45001"},
		{nil, false, ""},
	} {
		resp := srv.Handle(t.Context(), Request{Op: OpStartRuntime, AllowWarm: true, ReservedPorts: test.ports})
		if !resp.OK || resp.Warm != test.warm || rt.lastEnv[EnvT3ReservedPorts] != test.want {
			t.Fatalf("ports=%v warm=%t env=%q error=%s", test.ports, resp.Warm, rt.lastEnv[EnvT3ReservedPorts], resp.Error)
		}
	}
}
