package main

import (
	"testing"
)

func TestClassifyDirectWgetFailure(t *testing.T) {
	cases := []struct {
		name     string
		exitCode int
		output   string
		wantErr  bool
	}{
		{
			name:     "exit 0 succeeded",
			exitCode: 0,
			output:   "Connecting to 1.1.1.1 (1.1.1.1:80)",
			wantErr:  true,
		},
		{
			name:     "HTTP 403 proves remote reachability",
			exitCode: 1,
			output:   "Connecting to 1.1.1.1 (1.1.1.1:80)\nwget: server returned error: HTTP/1.1 403 Forbidden\n",
			wantErr:  true,
		},
		{
			name:     "HTTP 404 proves remote reachability",
			exitCode: 1,
			output:   "Connecting to 1.1.1.1 (1.1.1.1:80)\nwget: server returned error: HTTP/1.1 404 Not Found\n",
			wantErr:  true,
		},
		{
			name:     "HTTP 500 proves remote reachability",
			exitCode: 1,
			output:   "Connecting to 169.254.169.254 (169.254.169.254:80)\nwget: server returned error: HTTP/1.1 500 Internal Server Error\n",
			wantErr:  true,
		},
		{
			name:     "TLS error proves TCP reachability",
			exitCode: 1,
			output:   "Connecting to 1.1.1.1 (1.1.1.1:443)\nwget: note: TLS certificate validation not implemented\nwget: error getting response: SSL error\n",
			wantErr:  true,
		},
		{
			name:     "docker exec daemon error on exit 1",
			exitCode: 1,
			output:   "Error response from daemon: container og-ins_1 is not running\n",
			wantErr:  true,
		},
		{
			name:     "exit 125 docker error",
			exitCode: 125,
			output:   "docker: failed to exec\n",
			wantErr:  true,
		},
		{
			name:     "exit 127 command not found",
			exitCode: 127,
			output:   "OCI runtime exec failed: exec failed: wget: executable file not found in $PATH\n",
			wantErr:  true,
		},
		{
			name:     "empty output rejected",
			exitCode: 1,
			output:   "",
			wantErr:  true,
		},
		{
			name:     "can't connect network unreachable",
			exitCode: 1,
			output:   "Connecting to 1.1.1.1 (1.1.1.1:80)\nwget: can't connect to remote host (1.1.1.1): Network is unreachable\n",
			wantErr:  false,
		},
		{
			name:     "download timed out",
			exitCode: 1,
			output:   "Connecting to 1.1.1.1 (1.1.1.1:80)\nwget: download timed out\n",
			wantErr:  false,
		},
		{
			name:     "connection refused",
			exitCode: 1,
			output:   "Connecting to 169.254.169.254 (169.254.169.254:80)\nwget: can't connect to remote host (169.254.169.254): Connection refused\n",
			wantErr:  false,
		},
		{
			name:     "host unreachable",
			exitCode: 1,
			output:   "Connecting to 169.254.169.254 (169.254.169.254:80)\nwget: can't connect to remote host (169.254.169.254): Host is unreachable\n",
			wantErr:  false,
		},
		{
			name:     "operation not permitted",
			exitCode: 1,
			output:   "Connecting to 1.1.1.1 (1.1.1.1:80)\nwget: can't connect to remote host (1.1.1.1): Operation not permitted\n",
			wantErr:  false,
		},
		{
			name:     "bad address rejected for direct IP probe",
			exitCode: 1,
			output:   "wget: bad address '1.1.1.1'\n",
			wantErr:  true,
		},
		{
			name:     "wget embedded mid-line rejected",
			exitCode: 1,
			output:   "OCI runtime exec failed: wget: download timed out\n",
			wantErr:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyDirectWgetFailure("http://1.1.1.1", tc.exitCode, tc.output)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %q, got nil", tc.name)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.name, err)
			}
		})
	}
}

func TestParseBusyBoxNSLookup(t *testing.T) {
	const (
		host  = "rule-abc.e2e.example.net"
		proxy = "172.30.42.14"
	)

	cases := []struct {
		name     string
		exitCode int
		output   string
		wantOK   bool
		wantErr  bool
	}{
		{
			name:     "positive answer matching proxy IP (BusyBox 1.36 format)",
			exitCode: 0,
			output: "Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14:53\n\n" +
				"Non-authoritative answer:\n" +
				"Name:\trule-abc.e2e.example.net\n" +
				"Address: 172.30.42.14\n",
			wantOK:  true,
			wantErr: false,
		},
		{
			name:     "positive answer matching proxy IP (legacy Address 1 format)",
			exitCode: 0,
			output: "Server:    172.30.42.14\n" +
				"Address 1: 172.30.42.14\n\n" +
				"Name:      rule-abc.e2e.example.net.\n" +
				"Address 1: 172.30.42.14 opengent-egress\n",
			wantOK:  true,
			wantErr: false,
		},
		{
			name:     "Server header matches proxy but answer IP differs must be false",
			exitCode: 0,
			output: "Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14:53\n\n" +
				"Non-authoritative answer:\n" +
				"Name:\trule-abc.e2e.example.net\n" +
				"Address: 198.51.100.25\n",
			wantOK:  false,
			wantErr: false,
		},
		{
			name:     "Server header matches proxy with no answer section must be false",
			exitCode: 0,
			output: "Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14:53\n\n" +
				"Non-authoritative answer:\n",
			wantOK:  false,
			wantErr: false,
		},
		{
			name:     "NXDOMAIN policy denial returns false nil",
			exitCode: 1,
			output: "Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14:53\n\n" +
				"** server can't find rule-abc.e2e.example.net: NXDOMAIN\n",
			wantOK:  false,
			wantErr: false,
		},
		{
			name:     "REFUSED treated as probe error",
			exitCode: 1,
			output: "Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14:53\n\n" +
				"** server can't find rule-abc.e2e.example.net: REFUSED\n",
			wantOK:  false,
			wantErr: true,
		},
		{
			name:     "SERVFAIL treated as probe error",
			exitCode: 1,
			output: "Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14:53\n\n" +
				"** server can't find rule-abc.e2e.example.net: SERVFAIL\n",
			wantOK:  false,
			wantErr: true,
		},
		{
			name:     "exit 0 with SERVFAIL treated as probe error",
			exitCode: 0,
			output: "Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14:53\n\n" +
				"** server can't find rule-abc.e2e.example.net: SERVFAIL\n",
			wantOK:  false,
			wantErr: true,
		},
		{
			name:     "DNS timeout treated as probe error",
			exitCode: 1,
			output:   "nslookup: write to '172.30.42.14': Connection refused\n;; connection timed out; no servers could be reached\n",
			wantOK:   false,
			wantErr:  true,
		},
		{
			name:     "docker exec container missing error",
			exitCode: 1,
			output:   "Error response from daemon: No such container: og-ins_1\n",
			wantOK:   false,
			wantErr:  true,
		},
		{
			name:     "second Server block containing proxy IP after earlier matching Name block must be false",
			exitCode: 0,
			output: "Server:\t\t10.0.0.1\n" +
				"Address:\t10.0.0.1:53\n\n" +
				"Name:\trule-abc.e2e.example.net\n" +
				"Address: 198.51.100.25\n\n" +
				"Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14\n",
			wantOK:  false,
			wantErr: false,
		},
		{
			name:     "NXDOMAIN for unrelated domain rejected",
			exitCode: 1,
			output: "Server:\t\t172.30.42.14\n" +
				"Address:\t172.30.42.14:53\n\n" +
				"** server can't find other-host.e2e.example.net: NXDOMAIN\n",
			wantOK:  false,
			wantErr: true,
		},
		{
			name:     "mixed docker exec error and NXDOMAIN rejected",
			exitCode: 1,
			output: "Error response from daemon: container og-ins_1 is not running\n" +
				"** server can't find rule-abc.e2e.example.net: NXDOMAIN\n",
			wantOK:  false,
			wantErr: true,
		},
		{
			name:     "docker exec exit 125 error",
			exitCode: 125,
			output:   "docker exec failed\n",
			wantOK:   false,
			wantErr:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseBusyBoxNSLookup(tc.exitCode, tc.output, host, proxy)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got ok=%v err=nil", tc.name, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.name, err)
			}
			if got != tc.wantOK {
				t.Fatalf("parseBusyBoxNSLookup(%q) = %v, want %v", tc.name, got, tc.wantOK)
			}
		})
	}
}
