package egressapp

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
)

const EgressPolicyKey = "policy.json"

const (
	defaultSATokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token" //nolint:gosec // standard Kubernetes in-cluster ServiceAccount token mount path
	defaultSACAFile    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

// egressKubernetes 使用标准库直连集群内 Kubernetes REST/Watch API，避免仅因读取 1 个 Service 与 watch 1 个 ConfigMap
// 引入整套 k8s.io/client-go 导致 opengent-egress 二进制膨胀 ~45 MB（镜像双份 ~90 MB）。
type egressKubernetes struct {
	baseURL   string
	tokenFile string
	client    *http.Client
}

func newEgressKubernetes() (*egressKubernetes, error) {
	//nolint:forbidigo // standard Kubernetes in-cluster downward env vars injected by kubelet
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("in-cluster kubernetes config: KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT must be set")
	}
	caPEM, err := os.ReadFile(defaultSACAFile)
	if err != nil {
		return nil, fmt.Errorf("in-cluster kubernetes CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("in-cluster kubernetes CA: no valid PEM certificates")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	return &egressKubernetes{
		baseURL:   "https://" + net.JoinHostPort(host, port),
		tokenFile: defaultSATokenFile,
		client:    &http.Client{Transport: tr},
	}, nil
}

func (k *egressKubernetes) bearerToken() (string, error) {
	if k.tokenFile == "" {
		return "", nil
	}
	raw, err := os.ReadFile(k.tokenFile)
	if err != nil {
		return "", fmt.Errorf("read serviceaccount token: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

func (k *egressKubernetes) doGet(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	tok, err := k.bearerToken()
	if err != nil {
		return nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Accept", "application/json")
	return k.client.Do(req)
}

func splitRef(ref string) (namespace, name string, err error) {
	namespace, name, ok := strings.Cut(ref, "/")
	if !ok || namespace == "" || name == "" {
		return "", "", fmt.Errorf("want namespace/name, got %q", ref)
	}
	return namespace, name, nil
}

type k8sService struct {
	Spec struct {
		ClusterIP string `json:"clusterIP"`
	} `json:"spec"`
}

type k8sConfigMap struct {
	Metadata struct {
		Name            string `json:"name"`
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

type k8sConfigMapList struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Items []k8sConfigMap `json:"items"`
}

type k8sWatchEvent struct {
	Type   string          `json:"type"`
	Object json.RawMessage `json:"object"`
}

// Service 与 DaemonSet 同 Helm release 创建，启动初期 ClusterIP 可能尚未分配，需重试。
func (k *egressKubernetes) serviceIP(ctx context.Context, ref string, logger *slog.Logger) (netip.Addr, error) {
	ns, name, err := splitRef(ref)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("proxy service: %w", err)
	}
	path := fmt.Sprintf("/api/v1/namespaces/%s/services/%s", url.PathEscape(ns), url.PathEscape(name))
	for {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		resp, err := k.doGet(rctx, path)
		if err == nil {
			var svc k8sService
			if resp.StatusCode != http.StatusOK {
				err = fmt.Errorf("GET %s: HTTP %d", path, resp.StatusCode)
			} else if derr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&svc); derr != nil {
				err = derr
			} else if ip, perr := netip.ParseAddr(svc.Spec.ClusterIP); perr == nil && ip.Is4() {
				_ = resp.Body.Close()
				cancel()
				return ip, nil
			} else {
				err = fmt.Errorf("service %s has no IPv4 cluster IP (%q)", ref, svc.Spec.ClusterIP)
			}
			_ = resp.Body.Close()
		}
		cancel()
		logger.WarnContext(ctx, "waiting for the egress service", "service", ref, "error", err)
		select {
		case <-ctx.Done():
			return netip.Addr{}, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

func (k *egressKubernetes) watchPolicy(ctx context.Context, ref string, tables *egress.Tables, logger *slog.Logger) error {
	ns, name, err := splitRef(ref)
	if err != nil {
		return fmt.Errorf("policy configmap: %w", err)
	}
	load := func(cm k8sConfigMap) {
		var f egress.PolicyFile
		if err := json.Unmarshal([]byte(cm.Data[EgressPolicyKey]), &f); err != nil {
			logger.ErrorContext(ctx, "parse egress policy configmap; keeping the previous rules", "error", err)
			return
		}
		t, err := egress.NewTable(f)
		if err != nil {
			logger.ErrorContext(ctx, "load egress policy configmap; keeping the previous rules", "error", err)
			return
		}
		tables.Set(t)
		logger.InfoContext(ctx, "egress policy loaded", "instances", len(f.Instances), "policies", len(f.Policies), "resource_version", cm.Metadata.ResourceVersion)
	}

	fieldSel := url.QueryEscape("metadata.name=" + name)
	basePath := fmt.Sprintf("/api/v1/namespaces/%s/configmaps?fieldSelector=%s", url.PathEscape(ns), fieldSel)
	backoff := time.Second
	for ctx.Err() == nil {
		rv, lerr := k.listConfigMap(ctx, basePath, load)
		if lerr != nil {
			if ctx.Err() != nil {
				return nil
			}
			logger.WarnContext(ctx, "list egress policy configmap failed", "error", lerr, "retry_in", backoff)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 15*time.Second)
			continue
		}
		backoff = time.Second
		if werr := k.watchConfigMap(ctx, basePath, rv, load); werr != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "watch egress policy configmap ended; re-listing", "error", werr)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
		}
	}
	return nil
}

func (k *egressKubernetes) listConfigMap(ctx context.Context, basePath string, load func(k8sConfigMap)) (string, error) {
	lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := k.doGet(lctx, basePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var list k8sConfigMapList
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&list); err != nil {
		return "", err
	}
	for _, cm := range list.Items {
		load(cm)
	}
	return list.Metadata.ResourceVersion, nil
}

func (k *egressKubernetes) watchConfigMap(ctx context.Context, basePath, rv string, load func(k8sConfigMap)) error {
	watchPath := basePath + "&watch=true&timeoutSeconds=300"
	if rv != "" {
		watchPath += "&resourceVersion=" + url.QueryEscape(rv)
	}
	resp, err := k.doGet(ctx, watchPath)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	br := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > 0 {
			var ev k8sWatchEvent
			if jerr := json.Unmarshal(line, &ev); jerr == nil {
				switch ev.Type {
				case "ADDED", "MODIFIED":
					var cm k8sConfigMap
					if json.Unmarshal(ev.Object, &cm) == nil {
						load(cm)
					}
				case "ERROR":
					return errors.New("watch returned ERROR event (resourceVersion expired)")
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}
