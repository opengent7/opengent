package magpieplugin

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAddBoundedCapBoundaries(t *testing.T) {
	cases := []struct {
		name               string
		base, delta, limit int
		want               int
	}{
		{name: "normal", base: 100, delta: 50, limit: 1000, want: 150},
		{name: "exact_limit", base: 900, delta: 100, limit: 1000, want: 1000},
		{name: "clamps_to_limit", base: 900, delta: 200, limit: 1000, want: 1000},
		{name: "overflow_delta_maxint", base: 100, delta: math.MaxInt, limit: 4096, want: 4096},
		{name: "overflow_base_and_delta_maxint", base: math.MaxInt - 10, delta: math.MaxInt, limit: math.MaxInt, want: math.MaxInt},
		{name: "negative_base", base: -50, delta: 40, limit: 100, want: 40},
		{name: "negative_delta", base: 50, delta: -40, limit: 100, want: 50},
		{name: "zero_limit", base: 50, delta: 40, limit: 0, want: 0},
		{name: "negative_limit", base: 50, delta: 40, limit: -1, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := addBoundedCap(tc.base, tc.delta, tc.limit); got != tc.want {
				t.Fatalf("addBoundedCap(%d, %d, %d) = %d, want %d", tc.base, tc.delta, tc.limit, got, tc.want)
			}
		})
	}
}

func TestReadBoundedLineZeroCopyAndScratchLifecycle(t *testing.T) {
	t.Run("single_slice_zero_copy_no_scratch", func(t *testing.T) {
		br := bufio.NewReaderSize(strings.NewReader("hello\nworld"), 1024)
		var scratch []byte
		line, nextScratch, err := readBoundedLine(br, scratch, 1024)
		if err != nil || string(line) != "hello\n" || nextScratch != nil {
			t.Fatalf("line=%q scratch=%v err=%v", line, nextScratch, err)
		}
		line2, nextScratch2, err2 := readBoundedLine(br, nextScratch, 1024)
		if !errors.Is(err2, io.EOF) || string(line2) != "world" || nextScratch2 != nil {
			t.Fatalf("eof line=%q scratch=%v err=%v", line2, nextScratch2, err2)
		}
	})

	t.Run("multi_slice_exact_and_oversized_limits", func(t *testing.T) {
		exact := bytes.Repeat([]byte("a"), 255)
		exact = append(exact, '\n')
		br := bufio.NewReaderSize(bytes.NewReader(exact), 64)
		line, scratch, err := readBoundedLine(br, nil, 256)
		if err != nil || !bytes.Equal(line, exact) || len(scratch) != 256 {
			t.Fatalf("exact limit failed: len=%d scratchLen=%d err=%v", len(line), len(scratch), err)
		}

		over := bytes.Repeat([]byte("b"), 256)
		over = append(over, '\n')
		brOver := bufio.NewReaderSize(bytes.NewReader(over), 64)
		if _, _, err := readBoundedLine(brOver, scratch, 256); err == nil || !strings.Contains(err.Error(), "exceeds size limit") {
			t.Fatalf("oversized multi-slice err = %v, want exceeds size limit", err)
		}

		brSingleOver := bufio.NewReaderSize(strings.NewReader("0123456789\n"), 64)
		if _, _, err := readBoundedLine(brSingleOver, nil, 8); err == nil || !strings.Contains(err.Error(), "exceeds size limit") {
			t.Fatalf("oversized single-slice err = %v, want exceeds size limit", err)
		}
	})
}

func TestReadLoopFastChunkBoundaryMatrix(t *testing.T) {
	t.Run("back_to_back_zero_aliasing_and_multislice_scratch", func(t *testing.T) {
		p1 := bytes.Repeat([]byte("A"), 128)
		p2 := bytes.Repeat([]byte("B"), 200<<10)
		p3 := bytes.Repeat([]byte("C"), 64)
		p4 := bytes.Repeat([]byte("D"), 300<<10)
		payloads := [][]byte{p1, p2, p3, p4}

		var ndjson bytes.Buffer
		ndjson.WriteString(`{"id":"f1","event":"head","status":200,"headers":{"content-type":["text/plain"]}}` + "\n")
		for _, pl := range payloads {
			ndjson.WriteString(`{"id":"f1","event":"chunk","data":"` + base64.StdEncoding.EncodeToString(pl) + `"}` + "\n")
		}
		ndjson.WriteString(`{"id":"f1","result":null}` + "\n")

		pr, pw := io.Pipe()
		defer func() { _ = pr.Close() }()
		pf := &pendingFetch{
			headCh:  make(chan rpcFrame, 1),
			chunks:  make(chan []byte, len(payloads)+2),
			abortCh: make(chan struct{}),
			pw:      pw,
		}
		p := &pluginProc{
			stdin:   &syncBuffer{},
			calls:   make(map[string]*pendingCall),
			fetches: map[string]*pendingFetch{"f1": pf},
			done:    make(chan struct{}),
		}

		var received [][]byte
		var drainWG sync.WaitGroup
		drainWG.Add(1)
		go func() {
			defer drainWG.Done()
			for ch := range pf.chunks {
				received = append(received, ch)
			}
		}()

		p.readLoop(io.NopCloser(bytes.NewReader(ndjson.Bytes())))
		drainWG.Wait()

		head := <-pf.headCh
		if head.Status != http.StatusOK {
			t.Fatalf("head status = %d, want 200", head.Status)
		}
		if len(received) != len(payloads) {
			t.Fatalf("received %d chunks, want %d", len(received), len(payloads))
		}
		for i, want := range payloads {
			if !bytes.Equal(received[i], want) {
				t.Fatalf("chunk %d mutated/corrupted: got len=%d first=%q, want len=%d first=%q", i, len(received[i]), received[i][:min(8, len(received[i]))], len(want), want[:min(8, len(want))])
			}
		}
	})

	t.Run("fallback_and_edge_frames_parity", func(t *testing.T) {
		var ndjson bytes.Buffer
		ndjson.WriteString(`{"id":"f1","event":"head","status":200}` + "\n")
		ndjson.WriteString(`{"id":"f1","event":"chunk","data":"` + base64.StdEncoding.EncodeToString([]byte("fast-")) + `"}` + "\r\n")
		ndjson.WriteString(`{"id":"f1","event":"chunk","data":""}` + "\n")
		ndjson.WriteString(`{"id":"f1","event":"chunk"}` + "\n")
		ndjson.WriteString(`{"id":"f1","event":"chunk","data":"\/\/8="}` + "\n")
		ndjson.WriteString(`{"id":"f1","event":"chunk","data":"\u005a\u0051=="}` + "\n")
		ndjson.WriteString(`{"ID":"f1","EVENT":"chunk","DATA":"` + base64.StdEncoding.EncodeToString([]byte("-fold")) + `"}` + "\n")
		ndjson.WriteString(`{"\u0069d":"f1","event":"chunk","data":"` + base64.StdEncoding.EncodeToString([]byte("-esc")) + `"}` + "\n")
		ndjson.WriteString(`{"id":"f1","event":"chunk","data":"` + base64.StdEncoding.EncodeToString([]byte("-extra")) + `","extra":true}` + "\n")
		ndjson.WriteString(`{"id":"f1","event":"chunk","data":null}` + "\n")
		ndjson.WriteString(`{"id":"f1","event":"chunk","data":123}` + "\n")
		ndjson.WriteString(`{not valid json` + "\n")
		ndjson.WriteString(`{"id":"unknown_stream","event":"chunk","data":"!!!bad-ignored!!!"}` + "\n")
		ndjson.WriteString(`{"id":"c1","event":"chunk","data":"call-payload"}` + "\n")
		ndjson.WriteString(`{"id":"f1","event":"head","event":"chunk","data":"` + base64.StdEncoding.EncodeToString([]byte("-dup")) + `"}` + "\n")
		ndjson.WriteString(`{"id":"f1","result":null}` + "\n")

		pr, pw := io.Pipe()
		pf := &pendingFetch{
			headCh:  make(chan rpcFrame, 1),
			chunks:  make(chan []byte, 32),
			abortCh: make(chan struct{}),
			pw:      pw,
		}
		go pf.runWriter()

		callCh := make(chan rpcFrame, 1)
		p := &pluginProc{
			stdin:   &syncBuffer{},
			calls:   map[string]*pendingCall{"c1": {ch: callCh}},
			fetches: map[string]*pendingFetch{"f1": pf},
			done:    make(chan struct{}),
		}

		readDone := make(chan struct {
			data []byte
			err  error
		}, 1)
		go func() {
			data, err := io.ReadAll(pr)
			_ = pr.Close()
			readDone <- struct {
				data []byte
				err  error
			}{data: data, err: err}
		}()

		p.readLoop(io.NopCloser(bytes.NewReader(ndjson.Bytes())))

		head := <-pf.headCh
		if head.Status != http.StatusOK {
			t.Fatalf("head status = %d, want 200", head.Status)
		}
		select {
		case cf := <-callCh:
			if cf.ID != "c1" || cf.Event != "chunk" || cf.Data != "call-payload" {
				t.Fatalf("unexpected call frame: %+v", cf)
			}
		default:
			t.Fatal("expected pendingCall c1 to receive chunk-event frame")
		}
		res := <-readDone
		want := append([]byte("fast-"), 0xff, 0xff)
		want = append(want, 'e')
		want = append(want, []byte("-fold-esc-extra-dup")...)
		if res.err != nil || !bytes.Equal(res.data, want) {
			t.Fatalf("body = (%x, %v), want (%x, nil)", res.data, res.err, want)
		}
	})

	t.Run("fast_path_malformed_base64_and_limits_and_closed_stream", func(t *testing.T) {
		cases := []struct {
			name      string
			line      string
			preBytes  int64
			fillBuf   bool
			closed    bool
			wantErr   string
			wantAbort bool
		}{
			{
				name:    "invalid_base64_ascii",
				line:    `{"id":"f1","event":"chunk","data":"!!!bad!!!"}` + "\n",
				wantErr: "illegal base64",
			},
			{
				name:    "invalid_base64_raw_non_ascii",
				line:    "{\"id\":\"f1\",\"event\":\"chunk\",\"data\":\"\xff\xff\xff\xff\"}\n",
				wantErr: "illegal base64",
			},
			{
				name:      "exceeds_size_limit",
				line:      `{"id":"f1","event":"chunk","data":"YQ=="}` + "\n",
				preBytes:  maxFetchResponseBytes,
				wantErr:   "exceeded size limit",
				wantAbort: true,
			},
			{
				name:      "consumer_too_slow",
				line:      `{"id":"f1","event":"chunk","data":"YQ=="}` + "\n",
				fillBuf:   true,
				wantErr:   "consumer too slow",
				wantAbort: true,
			},
			{
				name:   "closed_stream_ignores_malformed_chunk",
				line:   `{"id":"f1","event":"chunk","data":"!!!bad!!!"}` + "\n",
				closed: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				stdinBuf := &syncBuffer{}
				pr, pw := io.Pipe()
				defer func() { _ = pr.Close() }()
				pf := &pendingFetch{
					headCh:    make(chan rpcFrame, 1),
					chunks:    make(chan []byte, fetchChunkBuffer),
					abortCh:   make(chan struct{}),
					pw:        pw,
					bytesRead: tc.preBytes,
					closed:    tc.closed,
				}
				if tc.fillBuf {
					for range fetchChunkBuffer {
						pf.chunks <- []byte("x")
					}
				}
				p := &pluginProc{
					stdin:   stdinBuf,
					calls:   make(map[string]*pendingCall),
					fetches: map[string]*pendingFetch{"f1": pf},
					done:    make(chan struct{}),
				}
				rpcR, rpcW := io.Pipe()
				go p.readLoop(rpcR)
				_, _ = io.WriteString(rpcW, tc.line)

				if tc.closed {
					_ = rpcW.Close()
					<-p.done
					select {
					case head, ok := <-pf.headCh:
						if ok {
							t.Fatalf("unexpected head on closed stream: %+v", head)
						}
					default:
					}
					return
				}

				head := <-pf.headCh
				if head.Error == nil || !strings.Contains(head.Error.Message, tc.wantErr) {
					_ = rpcW.Close()
					<-p.done
					t.Fatalf("head = %+v, want error containing %q", head, tc.wantErr)
				}
				waitDeadline := time.Now().Add(time.Second)
				for time.Now().Before(waitDeadline) {
					p.mu.Lock()
					running := p.abortRunning
					p.mu.Unlock()
					if !running && (!tc.wantAbort || strings.Contains(stdinBuf.String(), `"method":"abort"`)) {
						break
					}
					time.Sleep(time.Millisecond)
				}
				gotAbort := strings.Contains(stdinBuf.String(), `"method":"abort"`)
				_ = rpcW.Close()
				<-p.done
				if gotAbort != tc.wantAbort {
					t.Fatalf("abort sent = %v, want %v (stdin=%q)", gotAbort, tc.wantAbort, stdinBuf.String())
				}
			})
		}
	})

	t.Run("concurrent_readloop_and_cancel_under_race", func(_ *testing.T) {
		rpcR, rpcW := io.Pipe()
		pr1, pw1 := io.Pipe()
		pr2, pw2 := io.Pipe()
		defer func() { _ = pr1.Close(); _ = pr2.Close() }()
		pf1 := &pendingFetch{
			headCh:   make(chan rpcFrame, 1),
			headSent: true,
			chunks:   make(chan []byte, 256),
			abortCh:  make(chan struct{}),
			pw:       pw1,
		}
		pf2 := &pendingFetch{
			headCh:   make(chan rpcFrame, 1),
			headSent: true,
			chunks:   make(chan []byte, 256),
			abortCh:  make(chan struct{}),
			pw:       pw2,
		}
		go pf1.runWriter()
		go pf2.runWriter()

		p := &pluginProc{
			stdin:   &syncBuffer{},
			calls:   make(map[string]*pendingCall),
			fetches: map[string]*pendingFetch{"f1": pf1, "f2": pf2},
			done:    make(chan struct{}),
		}
		go p.readLoop(rpcR)

		var drainWG sync.WaitGroup
		drainWG.Add(2)
		go func() {
			defer drainWG.Done()
			_, _ = io.Copy(io.Discard, pr1)
		}()
		go func() {
			defer drainWG.Done()
			_, _ = io.Copy(io.Discard, pr2)
		}()

		chunkB64 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("z"), 4096))
		frame1 := []byte(`{"id":"f1","event":"chunk","data":"` + chunkB64 + `"}` + "\n")
		frame2 := []byte(`{"id":"f2","event":"chunk","data":"` + chunkB64 + `"}` + "\n")

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				if i == 50 {
					p.cancelFetch("f2", pf2, errors.New("cancelled"))
				}
				p.touch()
				_ = p.alive()
			}
		}()

		for range 200 {
			_, _ = rpcW.Write(frame1)
			_, _ = rpcW.Write(frame2)
		}
		_, _ = rpcW.Write([]byte(`{"id":"f1","result":null}` + "\n"))
		_ = rpcW.Close()

		wg.Wait()
		<-p.done
		drainWG.Wait()
	})
}

func TestEncodeFetchFrameParityAndScrubbing(t *testing.T) {
	cases := []struct {
		name string
		req  FetchRequest
	}{
		{
			name: "full_payload_with_special_chars_and_multiline_auth",
			req: FetchRequest{
				ProviderID: "prov-\"quote\"\\slash",
				AccountKey: "acc\n\t\x01",
				Model:      "model-<>&-中文",
				NPM:        "@ai-sdk/openai",
				URL:        "https://example.com/v1/chat?a=1&b=2",
				Method:     http.MethodPost,
				Headers: map[string]string{
					"Content-Type": "application/json",
					"X-Custom":     "val\"with\\escapes\nline",
				},
				Body:     []byte("hello world \x00\xff binary body"),
				AuthJSON: json.RawMessage("{\n  \"type\": \"oauth\",\r\n  \"access\": \"tok_secret_123\",\n  \"expires\": 123456\n}\n"),
				Options: map[string]bool{
					"free_only": true,
					"fast":      false,
				},
				SessionID: "sess_1",
			},
		},
		{
			name: "nil_maps_empty_body_and_empty_auth",
			req: FetchRequest{
				ProviderID: "p",
				URL:        "https://example.com",
				Method:     http.MethodGet,
			},
		},
		{
			name: "empty_non_nil_maps_and_compact_auth",
			req: FetchRequest{
				ProviderID: "p",
				URL:        "https://example.com",
				Method:     http.MethodPost,
				Headers:    map[string]string{},
				Options:    map[string]bool{},
				AuthJSON:   json.RawMessage(`{"type":"api","key":"sk-live-secret"}`),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const id = "f_test_1234"
			gotBytes, err := encodeFetchFrame(id, tc.req)
			if err != nil {
				t.Fatalf("encodeFetchFrame error: %v", err)
			}
			if len(gotBytes) == 0 || gotBytes[len(gotBytes)-1] != '\n' {
				t.Fatalf("frame must end with newline: %q", gotBytes)
			}
			if bytes.IndexByte(gotBytes[:len(gotBytes)-1], '\n') >= 0 || bytes.IndexByte(gotBytes[:len(gotBytes)-1], '\r') >= 0 {
				t.Fatalf("NDJSON frame contains internal line break: %q", gotBytes)
			}

			refPayload := map[string]any{
				"provider_id": tc.req.ProviderID,
				"account_key": tc.req.AccountKey,
				"model":       tc.req.Model,
				"npm":         tc.req.NPM,
				"url":         tc.req.URL,
				"method":      tc.req.Method,
				"headers":     tc.req.Headers,
				"options":     tc.req.Options,
				"session_id":  tc.req.SessionID,
			}
			if len(tc.req.Body) > 0 {
				refPayload["body_base64"] = base64.StdEncoding.EncodeToString(tc.req.Body)
			}
			if len(tc.req.AuthJSON) > 0 {
				refPayload["auth"] = json.RawMessage(tc.req.AuthJSON)
			}
			refBytes, err := json.Marshal(map[string]any{"id": id, "method": "fetch", "params": refPayload})
			if err != nil {
				t.Fatalf("reference marshal error: %v", err)
			}

			var gotObj, refObj any
			if err := json.Unmarshal(gotBytes, &gotObj); err != nil {
				t.Fatalf("unmarshal encoded frame: %v\nraw=%s", err, gotBytes)
			}
			if err := json.Unmarshal(refBytes, &refObj); err != nil {
				t.Fatalf("unmarshal ref frame: %v", err)
			}
			if !reflect.DeepEqual(gotObj, refObj) {
				t.Fatalf("encoded frame mismatch:\ngot: %#v\nref: %#v", gotObj, refObj)
			}
		})
	}

	t.Run("invalid_auth_json_rejected", func(t *testing.T) {
		for _, bad := range []string{"{broken", "   ", `{"a":1} extra`} {
			_, err := encodeFetchFrame("f_bad", FetchRequest{AuthJSON: json.RawMessage(bad)})
			if err == nil {
				t.Fatalf("expected error for invalid AuthJSON %q", bad)
			}
		}
	})

	t.Run("writeFetchFrame_clears_buffer_after_write", func(t *testing.T) {
		var capturedSlice []byte
		captureWriter := &sliceCapturingWriteCloser{onWrite: func(p []byte) {
			capturedSlice = p
		}}
		p := &pluginProc{
			stdin:   captureWriter,
			calls:   make(map[string]*pendingCall),
			fetches: make(map[string]*pendingFetch),
			done:    make(chan struct{}),
		}
		err := p.writeFetchFrame("f_scrub", FetchRequest{
			ProviderID: "prov",
			URL:        "https://example.com",
			Method:     http.MethodPost,
			Body:       []byte("top-secret-prompt-body"),
			AuthJSON:   json.RawMessage(`{"type":"api","key":"sk-super-secret-token"}`),
		})
		if err != nil {
			t.Fatalf("writeFetchFrame: %v", err)
		}
		if len(capturedSlice) == 0 {
			t.Fatal("expected non-empty captured slice")
		}
		for i, b := range capturedSlice[:cap(capturedSlice)] {
			if b != 0 {
				t.Fatalf("buffer byte %d was not cleared after writeFetchFrame: got 0x%02x", i, b)
			}
		}
	})

	t.Run("escaped_metadata_exact_tail_growth_no_reallocation_after_auth_and_body", func(t *testing.T) {
		body4K := bytes.Repeat([]byte("s"), 4<<10)
		auth := json.RawMessage(`{"type":"oauth","access":"tok_secret_exact_cap_test"}`)
		req := FetchRequest{
			ProviderID: "prov",
			AccountKey: "acc",
			Model:      strings.Repeat("\n", 150),
			NPM:        "@ai-sdk/openai",
			URL:        "https://example.com/v1/chat/completions",
			Method:     http.MethodPost,
			Headers: map[string]string{
				"Content-Type":  "application/json",
				"Authorization": "Bearer secret-header-\n-value",
			},
			Body:      body4K,
			AuthJSON:  auth,
			Options:   map[string]bool{"fast": true},
			SessionID: "sess_exact",
		}

		frame, err := encodeFetchFrame("f_exact_cap", req)
		if err != nil {
			t.Fatalf("encodeFetchFrame: %v", err)
		}
		if !json.Valid(bytes.TrimSuffix(frame, []byte("\n"))) {
			t.Fatalf("encoded frame is not valid JSON")
		}
		bodyPrefixIdx := bytes.Index(frame, []byte(fetchBodyFieldPrefix))
		if bodyPrefixIdx <= 0 {
			t.Fatalf("missing %s in frame", fetchBodyFieldPrefix)
		}
		wantTail, ok := fetchFrameTailLen(base64.StdEncoding.EncodedLen(len(body4K)), len(auth))
		if !ok {
			t.Fatal("fetchFrameTailLen failed")
		}
		if gotTail := len(frame) - bodyPrefixIdx; gotTail != wantTail {
			t.Fatalf("tail len = %d, want %d", gotTail, wantTail)
		}
		exactGrowthCap := cap(make([]byte, bodyPrefixIdx, len(frame)))
		if cap(frame) != exactGrowthCap {
			t.Fatalf("frame cap = %d (len=%d), want exact single-growth cap %d (reallocated after body/auth write)", cap(frame), len(frame), exactGrowthCap)
		}

		for _, tc := range []struct {
			name string
			body []byte
			auth json.RawMessage
		}{
			{name: "body_and_auth", body: body4K, auth: auth},
			{name: "body_only", body: body4K},
			{name: "auth_only", auth: auth},
			{name: "neither"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for nlCount := 140; nlCount <= 170; nlCount += 5 {
					subReq := req
					subReq.Model = strings.Repeat("\n", nlCount)
					subReq.Body = tc.body
					subReq.AuthJSON = tc.auth

					var captured []byte
					w := &sliceCapturingWriteCloser{onWrite: func(p []byte) {
						captured = p
					}}
					p := &pluginProc{
						stdin:   w,
						calls:   make(map[string]*pendingCall),
						fetches: make(map[string]*pendingFetch),
						done:    make(chan struct{}),
					}
					if err := p.writeFetchFrame("f_sweep", subReq); err != nil {
						t.Fatalf("nlCount=%d writeFetchFrame: %v", nlCount, err)
					}
					for i, b := range captured[:cap(captured)] {
						if b != 0 {
							t.Fatalf("nlCount=%d byte %d uncleared: 0x%02x", nlCount, i, b)
						}
					}
				}
			})
		}
	})
}

type sliceCapturingWriteCloser struct {
	onWrite func([]byte)
}

func (w *sliceCapturingWriteCloser) Write(p []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite(p)
	}
	return len(p), nil
}

func (w *sliceCapturingWriteCloser) Close() error { return nil }
