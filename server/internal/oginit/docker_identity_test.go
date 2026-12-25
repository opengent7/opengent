package oginit

import (
	"bytes"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestDockerIdentityRefusesUnframedPartialOrOversizedInput(t *testing.T) {
	for _, s := range []string{"", "\x00\x00", "\x00\x00\x00\x00", "\x00\x00\x00\x04abc", "\x00\x01\x00\x01", "\x00\x00\x00\x03a\x00c", "\x00\x00\x00\x03a c"} {
		if _, err := readDockerToken(strings.NewReader(s)); err == nil {
			t.Fatal("invalid frame accepted")
		}
	}
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(3))
	buf.WriteString("abc")
	if b, err := readDockerToken(&buf); err != nil || string(b) != "abc" {
		t.Fatal("valid frame rejected")
	}
	for _, args := range [][]string{nil, {"status", "/tmp"}, {"write", "--dir", t.TempDir()}, {"unknown"}} {
		if err := RunDockerIdentity(args, strings.NewReader("secret"), &buf); err == nil || buf.Len() != 0 {
			t.Fatal("unsafe arguments or output")
		}
	}
}

func identityTestDir(t *testing.T) (string, *os.Root) {
	t.Helper()
	path := t.TempDir()
	if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // private directory fixture
		t.Fatal(err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return path, root
}

func TestDockerIdentityReservationAndMarker(t *testing.T) {
	path, root := identityTestDir(t)
	check := func(token, want string) {
		t.Helper()
		var input []byte
		if token != "" {
			input = []byte(token)
		}
		got, err := dockerIdentity(root, "ins_1", "", input)
		if err != nil || got != want {
			t.Fatalf("state=%q want=%q err=%v", got, want, err)
		}
	}
	check("", "ready")
	if err := os.WriteFile(filepath.Join(path, ".needs-token"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("", "missing")
	check("first", "written")
	if f, err := root.Lstat(dockerToken); err != nil || f.Mode() != 0o600 {
		t.Fatal("invalid token permissions")
	}
	previous := dockerToken
	for _, name := range []string{dockerToken, dockerToken + ".claimed", dockerToken + ".pending"} {
		if err := root.Rename(previous, name); err != nil {
			t.Fatal(err)
		}
		check("", "pending")
		check("first", "reserved")
		check("other", "conflict")
		if b, err := root.ReadFile(name); err != nil || string(b) != "first" {
			t.Fatal("reservation replaced")
		}
		previous = name
	}
	if err := root.Remove(previous); err != nil {
		t.Fatal(err)
	}
	check("", "missing")
	check("replacement", "written")
}

func TestDockerIdentityRejectsUnsafeTargets(t *testing.T) {
	for _, name := range []string{dockerToken, dockerToken + ".pending", dockerToken + ".claimed", ".needs-token", "instance.pem"} {
		t.Run(name, func(t *testing.T) {
			path, root := identityTestDir(t)
			if err := os.WriteFile(filepath.Join(path, "outside"), []byte("test"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := root.Symlink("outside", name); err != nil {
				t.Fatal(err)
			}
			if _, err := dockerIdentity(root, "ins_1", "", []byte("other")); err == nil {
				t.Fatal("symlink accepted")
			}
			if err := root.Remove(name); err != nil {
				t.Fatal(err)
			}
			if err := root.Link("outside", name); err != nil {
				t.Fatal(err)
			}
			if _, err := dockerIdentity(root, "ins_1", "", []byte("other")); err == nil {
				t.Fatal("hard link accepted")
			}
		})
	}
	path, root := identityTestDir(t)
	if err := os.Chmod(path, 0o755); err != nil { //nolint:gosec // intentional unsafe directory fixture
		t.Fatal(err)
	}
	if _, err := dockerIdentity(root, "ins_1", "", []byte("input")); err == nil {
		t.Fatal("permissive directory accepted")
	}
}

func TestDockerIdentityCertificateAndMarker(t *testing.T) {
	path, root := identityTestDir(t)
	instance := ids.New(ids.Instance)
	ca, caPEM, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	key, csr, err := pki.NewKeyAndCSR(instance)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignInstance(csr, instance, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("instance.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
	write("ca.pem", caPEM)
	if state, err := dockerIdentity(root, instance, "", nil); err != nil || state != "ready" {
		t.Fatal("missing key was accepted")
	}
	write("instance-key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	if state, err := dockerIdentity(root, instance, "", []byte("ignore")); err != nil || state != "valid" {
		t.Fatalf("certificate state=%s err=%v", state, err)
	}
	if state, _ := dockerIdentity(root, instance, "wrong-pin", nil); state != "ready" {
		t.Fatal("wrong CA pin accepted")
	}
	if state, _ := dockerIdentity(root, "wrong-instance", "", nil); state != "ready" {
		t.Fatal("wrong instance accepted")
	}
	expired, err := ca.SignInstance(csr, instance, -time.Second)
	if err != nil {
		t.Fatal(err)
	}
	write("instance.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: expired.Raw}))
	if state, _ := dockerIdentity(root, instance, "", nil); state != "ready" {
		t.Fatal("expired certificate accepted")
	}
	write("instance.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
	write(".needs-token", []byte("1"))
	if state, _ := dockerIdentity(root, instance, "", nil); state != "missing" {
		t.Fatal("marker must take precedence")
	}
}
