package operator

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSecretStoreReplaceInitializesEmptyData(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "operator", Name: "identity"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sec).Build()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	store := NewSecretStore(c, sec.Namespace, sec.Name)
	cert := tls.Certificate{PrivateKey: key, Certificate: [][]byte{[]byte("test certificate")}}
	if err := store.Replace(cert); err != nil {
		t.Fatalf("replace certificate in empty secret: %v", err)
	}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(sec), sec); err != nil {
		t.Fatal(err)
	}
	if len(sec.Data[keyCert]) == 0 || len(sec.Data[keyKey]) == 0 {
		t.Fatal("certificate and key were not stored")
	}
}
