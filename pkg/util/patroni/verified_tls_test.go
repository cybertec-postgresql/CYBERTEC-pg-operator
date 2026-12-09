package patroni

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/constants"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	v1 "k8s.io/api/core/v1"
)

func TestVerifiedPatroniTransport(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	caFile := filepath.Join(t.TempDir(), "ca.crt")
	writeCertificates(t, caFile, server.Certificate().Raw)
	serverName := server.Certificate().DNSNames[0]

	response, err := newVerifiedHTTPClient(nil, serverName, caFile).Get(server.URL)
	if err != nil {
		t.Fatalf("trusted server must succeed: %v", err)
	}
	response.Body.Close()

	if _, err := newVerifiedHTTPClient(nil, "wrong-server.invalid", caFile).Get(server.URL); err == nil {
		t.Fatal("wrong hostname accepted")
	}

	foreignCA := newPatroniCertificate(t, serverName).Certificate[0]
	writeCertificates(t, caFile, foreignCA)
	if _, err := newVerifiedHTTPClient(nil, serverName, caFile).Get(server.URL); err == nil {
		t.Fatal("untrusted CA accepted")
	}

	if err := os.WriteFile(caFile, []byte("invalid trust bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newVerifiedHTTPClient(nil, serverName, caFile).Get(server.URL); err == nil {
		t.Fatal("invalid CA accepted")
	}

	missingCA := filepath.Join(t.TempDir(), "missing-ca.crt")
	if _, err := newVerifiedHTTPClient(nil, serverName, missingCA).Get(server.URL); err == nil {
		t.Fatal("missing CA accepted")
	}
}

func TestVerifiedPatroniTransportRejectsMissingServerNameAndRedirects(t *testing.T) {
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.invalid", http.StatusFound)
	}))
	t.Cleanup(redirect.Close)

	caFile := filepath.Join(t.TempDir(), "ca.crt")
	writeCertificates(t, caFile, redirect.Certificate().Raw)
	serverName := redirect.Certificate().DNSNames[0]

	if _, err := newVerifiedHTTPClient(nil, "", caFile).Get(redirect.URL); err == nil {
		t.Fatal("missing server name accepted")
	}

	response, err := newVerifiedHTTPClient(nil, serverName, caFile).Get(redirect.URL)
	if err != nil {
		t.Fatalf("redirect response failed: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusFound {
		t.Fatalf("redirect was followed: got status %d", response.StatusCode)
	}
}

func TestPatroniTransportFollowsTargetPodDeclaration(t *testing.T) {
	pod := &v1.Pod{
		Spec:   v1.PodSpec{Containers: []v1.Container{{Name: constants.PostgresContainerName}}},
		Status: v1.PodStatus{PodIP: "192.0.2.8"},
	}
	certEnv := v1.EnvVar{
		Name:  "SPILO_CONFIGURATION",
		Value: `{"restapi":{"certfile":"/tls/tls.crt"}}`,
	}
	envOnly := v1.EnvVar{
		Name:  "PATRONI_RESTAPI_CERTFILE",
		Value: "/tls/tls.crt",
	}
	unreadable := v1.EnvVar{Name: "SPILO_CONFIGURATION", Value: "not-json"}
	cases := []struct {
		name   string
		caFile string
		env    []v1.EnvVar
		scheme string
	}{
		{name: "default", scheme: "http"},
		{name: "pod certificate without an operator CA", env: []v1.EnvVar{certEnv}, scheme: "http"},
		{name: "unreadable configuration without an operator CA", env: []v1.EnvVar{unreadable}, scheme: "http"},
		{name: "operator CA only", caFile: "ca.crt", scheme: "http"},
		{name: "environment variable only", caFile: "ca.crt", env: []v1.EnvVar{envOnly}, scheme: "http"},
		{name: "operator CA and pod certificate", caFile: "ca.crt", env: []v1.EnvVar{certEnv}, scheme: "https"},
		{name: "unreadable configuration with an operator CA", caFile: "ca.crt", env: []v1.EnvVar{unreadable}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pod.Spec.Containers[0].Env = tc.env
			client := New(nil, nil, "", tc.caFile)
			url, err := client.apiURL(pod)
			if tc.scheme == "" {
				if err == nil || !strings.Contains(err.Error(), "SPILO_CONFIGURATION") || url != "" {
					t.Fatalf("expected a configuration error, got URL %q and error %v", url, err)
				}
				return
			}
			if want := tc.scheme + "://192.0.2.8:8008"; err != nil || url != want {
				t.Fatalf("expected URL %q, got %q and error %v", want, url, err)
			}
		})
	}
}

func TestPatroniReloadsRotatedCA(t *testing.T) {
	const serverName = "acid-minimal.default.svc.cluster.local"
	startServer := func() *httptest.Server {
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		s.TLS = &tls.Config{Certificates: []tls.Certificate{newPatroniCertificate(t, serverName)}}
		s.StartTLS()
		t.Cleanup(s.Close)
		return s
	}
	oldServer := startServer()
	newServer := startServer()
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	mtime := time.Now().Add(-time.Hour)
	updateBundle := func(certificates ...[]byte) {
		t.Helper()
		writeCertificates(t, caFile, certificates...)
		mtime = mtime.Add(time.Minute)
		if err := os.Chtimes(caFile, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	oldCA := oldServer.Certificate().Raw
	newCA := newServer.Certificate().Raw
	updateBundle(oldCA)
	logger, logHook := logrustest.NewNullLogger()
	client := newVerifiedHTTPClient(logrus.NewEntry(logger), serverName, caFile)
	check := func(server *httptest.Server, trusted bool) {
		t.Helper()
		response, err := client.Get(server.URL)
		if response != nil {
			response.Body.Close()
		}
		if (err == nil) != trusted {
			t.Fatalf("request to %s: expected trusted=%t, got error %v", server.URL, trusted, err)
		}
	}
	check(oldServer, true)
	check(newServer, false)

	if err := os.Remove(caFile); err != nil {
		t.Fatal(err)
	}
	oldServer.CloseClientConnections()
	check(oldServer, true)
	if err := os.WriteFile(caFile, []byte("invalid trust bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldServer.CloseClientConnections()
	check(oldServer, true)

	updateBundle(oldCA, newCA)
	check(newServer, true)
	check(oldServer, true)

	updateBundle(newCA)
	check(oldServer, false)
	check(newServer, true)

	entries := logHook.AllEntries()
	if len(entries) != 2 {
		t.Fatalf("expected warnings for both failed reloads, got %v", entries)
	}
	for i, want := range []string{"stat Patroni CA file", "no PEM certificates"} {
		entry := entries[i]
		err, ok := entry.Data[logrus.ErrorKey].(error)
		if entry.Level != logrus.WarnLevel || !ok || !strings.Contains(err.Error(), want) {
			t.Errorf("expected a warning about %q, got %+v", want, entry)
		}
	}
}

func writeCertificates(t *testing.T, path string, certificates ...[]byte) {
	t.Helper()
	var bundle []byte
	for _, certificate := range certificates {
		bundle = append(bundle, pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: certificate,
		})...)
	}
	if err := os.WriteFile(path, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
}

func newPatroniCertificate(t *testing.T, serverName string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(42),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{serverName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{certificate}, PrivateKey: key}
}
