package service

import (
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func TestPropLockedBufferRedactionAndTailCap(t *testing.T) {
	proptest.Check(t, 200, func(t *testing.T, g *proptest.Gen) {
		// Generate either realistic registration tokens or tricky self-overlapping tokens.
		var token string
		switch g.Int(0, 3) {
		case 0:
			token = "ogrt_" + g.AlphaNum(16, 40)
		case 1:
			// Self-overlapping prefix/suffix pattern (e.g., abababc)
			unit := g.AlphaNum(2, 4)
			token = unit + unit + unit + "Z" + g.AlphaNum(2, 6)
		case 2:
			// Repeated character prefix
			token = strings.Repeat("X", g.Int(4, 10)) + g.AlphaNum(6, 16)
		default:
			token = g.AlphaNum(8, 32)
		}

		// Build a log stream containing filler (from an alphabet avoiding accidental matches),
		// full tokens, adjacent tokens, partial prefixes, and >16 KiB spans to exercise tail eviction.
		var logSB strings.Builder
		totalTarget := g.Int(128, 3*sshInstallOutputMB)
		const fillerAlpha = "abcdef0123456789 \n:=/-_."
		writeFiller := func(n int) {
			for range n {
				logSB.WriteByte(fillerAlpha[g.Int(0, len(fillerAlpha)-1)])
			}
		}

		for logSB.Len() < totalTarget {
			switch g.Int(0, 5) {
			case 0:
				// Full token
				logSB.WriteString(token)
			case 1:
				// Back-to-back tokens
				logSB.WriteString(token)
				logSB.WriteString(token)
			case 2:
				// Partial token prefix followed immediately by full token (overlapping match!)
				prefLen := g.Int(1, len(token)-1)
				logSB.WriteString(token[:prefLen])
				logSB.WriteString(token)
			case 3:
				// Partial token prefix followed by non-matching delimiter
				prefLen := g.Int(1, len(token)-1)
				logSB.WriteString(token[:prefLen])
				logSB.WriteString("!\n")
			default:
				writeFiller(g.Int(16, 2048))
			}
		}
		// Terminate with a sentinel newline that cannot be a prefix of token so final output
		// matches the exact offline reference oracle.
		const endSentinel = "\n---END---\n"
		if !strings.HasPrefix(token, "\n") {
			logSB.WriteString(endSentinel)
		}
		fullLog := []byte(logSB.String())

		// Split into random 1..512 byte chunks (and occasionally huge >16KiB single chunks).
		var chunks [][]byte
		if g.Int(0, 7) == 0 {
			chunks = [][]byte{fullLog}
		} else {
			chunks = g.ChunkSplit(fullLog, 1, 512)
		}

		lb := &lockedBuffer{token: token}
		for i, ch := range chunks {
			n, err := lb.Write(ch)
			if err != nil || n != len(ch) {
				t.Fatalf("Write(chunk %d len=%d) = (%d, %v)", i, len(ch), n, err)
			}
			// Take mid-stream snapshots frequently (including at every chunk for small streams).
			if len(chunks) <= 32 || i%g.Int(1, 7) == 0 {
				snap := lb.String()
				if len(snap) > sshInstallOutputMB {
					t.Fatalf("mid-stream snapshot exceeded 16KiB cap: len=%d > %d", len(snap), sshInstallOutputMB)
				}
				if strings.Contains(snap, token) {
					t.Fatalf("mid-stream snapshot leaked token %q at chunk %d", token, i)
				}
			}
		}

		got := lb.String()
		if len(got) > sshInstallOutputMB {
			t.Fatalf("final output exceeded 16KiB cap: len=%d > %d", len(got), sshInstallOutputMB)
		}
		if strings.Contains(got, token) {
			t.Fatalf("final output leaked token %q", token)
		}

		// Differential check against full offline redaction + 16KiB tail truncation.
		if !strings.HasPrefix(token, "\n") {
			want := strings.ReplaceAll(string(fullLog), token, "[token]")
			if len(want) > sshInstallOutputMB {
				want = want[len(want)-sshInstallOutputMB:]
			}
			if got != want {
				t.Fatalf("redacted tail mismatch (len got=%d want=%d)", len(got), len(want))
			}
		}
	})
}

func TestPropLockedBufferMidTokenSnapshotAndRaceSafety(t *testing.T) {
	proptest.Check(t, 80, func(t *testing.T, g *proptest.Gen) {
		token := "ogrt_SECRET_" + g.AlphaNum(16, 28)
		cut := g.Int(1, len(token)-1)
		prefix := token[:cut]
		suffix := token[cut:]

		// Writing ONLY a prefix and snapshotting must hide the pending prefix behind [token].
		lb := &lockedBuffer{token: token}
		lb.WriteString("before:" + prefix)
		mid := lb.String()
		if len(mid) > sshInstallOutputMB {
			t.Fatalf("mid snapshot len=%d > %d", len(mid), sshInstallOutputMB)
		}
		if strings.Contains(mid, prefix) && len(prefix) >= 4 && !strings.Contains("before:[token]", prefix) {
			t.Fatalf("mid-token snapshot leaked pending prefix %q in %q", prefix, mid)
		}
		if !strings.HasSuffix(mid, "[token]") {
			t.Fatalf("expected pending prefix to render as [token], got %q", mid)
		}
		// Completing the token must still redact it cleanly.
		lb.WriteString(suffix + ":after\n")
		if got := lb.String(); got != "before:[token]:after\n" {
			t.Fatalf("completed token mismatch: got %q", got)
		}

		// Concurrent Write + String safety under -race.
		concurrent := &lockedBuffer{token: token}
		payload := []byte(strings.Repeat("line "+token+" ok\n", 40))
		chunks := g.ChunkSplit(payload, 1, 64)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, ch := range chunks {
				_, _ = concurrent.Write(ch)
			}
		}()
		for range 20 {
			s := concurrent.String()
			if len(s) > sshInstallOutputMB || strings.Contains(s, token) {
				t.Errorf("concurrent snapshot violated invariants: len=%d leaked=%v", len(s), strings.Contains(s, token))
			}
		}
		wg.Wait()
		if final := concurrent.String(); len(final) > sshInstallOutputMB || strings.Contains(final, token) {
			t.Fatalf("final concurrent output violated invariants: len=%d leaked=%v", len(final), strings.Contains(final, token))
		}
	})
}
