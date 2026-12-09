package patroni

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"

	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/constants"
	"github.com/sirupsen/logrus"
	v1 "k8s.io/api/core/v1"
)

// Check the target Pod so HTTP and HTTPS Pods can coexist during a rollout.
func podDeclaresAPICertificate(pod *v1.Pod) (bool, error) {
	for _, container := range pod.Spec.Containers {
		if container.Name != constants.PostgresContainerName {
			continue
		}

		for _, env := range container.Env {
			if env.Name != "SPILO_CONFIGURATION" {
				continue
			}

			var config *struct {
				RestAPI struct {
					CertFile string `json:"certfile"`
				} `json:"restapi"`
			}
			if err := json.Unmarshal([]byte(env.Value), &config); err != nil {
				return false, fmt.Errorf("read SPILO_CONFIGURATION for Pod %s/%s: %w", pod.Namespace, pod.Name, err)
			}
			if config == nil {
				return false, fmt.Errorf("read SPILO_CONFIGURATION for Pod %s/%s: expected a JSON object", pod.Namespace, pod.Name)
			}
			return config.RestAPI.CertFile != "", nil
		}
	}

	return false, nil
}

type patroniTLSTransport struct {
	caFile     string
	serverName string
	logger     *logrus.Entry
	mu         sync.Mutex
	caInfo     os.FileInfo
	transport  *http.Transport
}

func (t *patroniTLSTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "https" {
		return http.DefaultTransport.RoundTrip(request)
	}
	transport, err := t.refresh()
	if err != nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, err
	}
	return transport.RoundTrip(request)
}

func (t *patroniTLSTransport) refresh() (*http.Transport, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.serverName == "" {
		return nil, errors.New("patroni TLS requires the cluster server name")
	}

	if err := t.reloadCA(); err != nil {
		if t.transport == nil {
			return nil, err
		}
		t.logger.WithError(err).Warn("could not reload Patroni CA, keeping the previous trust bundle")
	}
	return t.transport, nil
}

func (t *patroniTLSTransport) reloadCA() error {
	info, err := os.Stat(t.caFile)
	if err != nil {
		return fmt.Errorf("stat Patroni CA file %q: %w", t.caFile, err)
	}

	// Secret volumes replace the file when Kubernetes projects a new bundle.
	if t.caInfo != nil && info.ModTime().Equal(t.caInfo.ModTime()) && info.Size() == t.caInfo.Size() && os.SameFile(info, t.caInfo) {
		return nil
	}

	file, err := os.Open(t.caFile)
	if err != nil {
		return fmt.Errorf("open Patroni CA file %q: %w", t.caFile, err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return fmt.Errorf("stat open Patroni CA file %q: %w", t.caFile, err)
	}
	ca, err := io.ReadAll(file)
	if err != nil {
		return fmt.Errorf("read Patroni CA file %q: %w", t.caFile, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return fmt.Errorf("no PEM certificates in Patroni CA file %q", t.caFile)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
		ServerName: t.serverName,
	}

	// Use a new connection pool so new requests use the updated trust bundle.
	if t.transport != nil {
		t.transport.CloseIdleConnections()
	}
	t.caInfo = info
	t.transport = transport
	return nil
}

func newVerifiedHTTPClient(logger *logrus.Entry, serverName, caFile string) *http.Client {
	client := &http.Client{Timeout: timeout}
	if caFile == "" {
		return client
	}
	if logger == nil {
		logger = logrus.NewEntry(logrus.StandardLogger())
	}
	client.Transport = &patroniTLSTransport{caFile: caFile, serverName: serverName, logger: logger}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	return client
}
