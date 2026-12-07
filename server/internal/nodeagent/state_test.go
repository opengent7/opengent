package nodeagent

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestFileCertStoreReplaceFailurePreservesIdentity(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"legacy", "combined"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			oldCert := newStateCertificate(t)
			writeLegacyIdentity(t, dir, oldCert)
			store := &FileCertStore{dir: dir}
			if name == "combined" {
				require.NoError(t, store.Replace(oldCert))
			}

			path := filepath.Join(dir, certFile)
			backup := path + ".saved"
			require.NoError(t, os.Rename(path, backup))
			require.NoError(t, os.Mkdir(path, 0o700))
			require.Error(t, store.Replace(newStateCertificate(t)))
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.Rename(backup, path))

			got, err := (&FileCertStore{dir: dir}).Certificate()
			require.NoError(t, err)
			require.Equal(t, oldCert.Certificate, got.Certificate)
			require.True(t, oldCert.PrivateKey.(*ecdsa.PrivateKey).Equal(got.PrivateKey))
			temps, err := filepath.Glob(filepath.Join(dir, ".tmp-*"))
			require.NoError(t, err)
			require.Empty(t, temps)
		})
	}
}

func TestFileCertStoreLegacyUpgrade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	oldCert := newStateCertificate(t)
	writeLegacyIdentity(t, dir, oldCert)
	store := &FileCertStore{dir: dir}
	got, err := store.Certificate()
	require.NoError(t, err)
	require.Equal(t, oldCert.Certificate, got.Certificate)

	newCert := newStateCertificate(t)
	require.NoError(t, store.Replace(newCert))
	info, err := os.Stat(filepath.Join(dir, certFile))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	require.NoError(t, os.Remove(filepath.Join(dir, keyFile)))
	got, err = (&FileCertStore{dir: dir}).Certificate()
	require.NoError(t, err)
	require.Equal(t, newCert.Certificate, got.Certificate)
	require.True(t, newCert.PrivateKey.(*ecdsa.PrivateKey).Equal(got.PrivateKey))
}

func TestFileCertStoreRejectsMismatchedIdentity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := &FileCertStore{dir: dir}
	oldCert := newStateCertificate(t)
	require.NoError(t, store.Replace(oldCert))
	badCert := newStateCertificate(t)
	badCert.PrivateKey = oldCert.PrivateKey
	require.Error(t, store.Replace(badCert))
	got, err := (&FileCertStore{dir: dir}).Certificate()
	require.NoError(t, err)
	require.Equal(t, oldCert.Certificate, got.Certificate)
}

func TestFileCertStoreDoesNotFallbackFromInvalidEmbeddedKey(t *testing.T) {
	t.Parallel()
	for _, blockType := range []string{"PRIVATE KEY", "EC PRIVATE KEY", "RSA PRIVATE KEY"} {
		t.Run(blockType, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeLegacyIdentity(t, dir, newStateCertificate(t))
			root, err := os.OpenRoot(dir)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, root.Close()) })
			data, err := root.ReadFile(certFile)
			require.NoError(t, err)
			data = append(data, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: []byte("invalid")})...)
			require.NoError(t, root.WriteFile(certFile, data, 0o600))
			_, err = (&FileCertStore{dir: dir}).Certificate()
			require.Error(t, err)
		})
	}
}

func TestFileCertStoreConcurrentReplacement(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"shared_store", "independent_stores"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			certs := []tls.Certificate{newStateCertificate(t), newStateCertificate(t)}
			writeLegacyIdentity(t, dir, certs[0])
			writer := &FileCertStore{dir: dir}
			reader := writer
			if name == "independent_stores" {
				reader = &FileCertStore{dir: dir}
			}
			var group errgroup.Group
			group.Go(func() error {
				for i := range 50 {
					if err := writer.Replace(certs[i%len(certs)]); err != nil {
						return err
					}
				}
				return nil
			})
			group.Go(func() error {
				for range 100 {
					cert, err := reader.Certificate()
					if err != nil {
						return err
					}
					leaf, err := x509.ParseCertificate(cert.Certificate[0])
					if err != nil {
						return err
					}
					if !cert.PrivateKey.(*ecdsa.PrivateKey).PublicKey.Equal(leaf.PublicKey) {
						return fmt.Errorf("certificate and private key do not match")
					}
				}
				return nil
			})
			require.NoError(t, group.Wait())
		})
	}
}

func newStateCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("state-test", clock.Real{})
	require.NoError(t, err)
	key, csr, err := pki.NewKeyAndCSR("node")
	require.NoError(t, err)
	leaf, err := ca.SignNode(csr, ids.New(ids.Node), time.Hour)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{leaf.Raw, ca.Certificate().Raw}, PrivateKey: key, Leaf: leaf}
}

func writeLegacyIdentity(t *testing.T, dir string, cert tls.Certificate) {
	t.Helper()
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, keyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600))
	var certPEM []byte
	for _, der := range cert.Certificate {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, certFile), certPEM, 0o600))
}
