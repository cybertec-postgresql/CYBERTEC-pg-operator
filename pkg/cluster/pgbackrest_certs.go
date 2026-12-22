package cluster

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/k8sutil"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// certRenewalWindow is how long before their expiry the pgBackRest certificates are replaced.
	certRenewalWindow = 30 * 24 * time.Hour
	// certRenewedAnnotation is the time of the last renewal. It is set on the secret and copied to the pod templates:
	// pgBackRest servers read the certificates only at start, the change makes the pods load the new ones. It is absent
	// until the first renewal, so nothing restarts because of an operator upgrade.
	certRenewedAnnotation = "cpo.opensource.cybertec.at/pgbackrest-certs-renewed"
)

// syncPgbackrestCertSecret creates the secret with the certificates between the PostgreSQL pods and the repo host, and
// replaces them before they expire. podsExist tells whether there are pods that have to load new certificates.
func (c *Cluster) syncPgbackrestCertSecret(podsExist bool) error {
	name := c.getPgbackrestCertSecretName()
	secrets := c.KubeClient.Secrets(c.Namespace)

	secret, err := secrets.Get(context.TODO(), name, metav1.GetOptions{})
	if err != nil && !k8sutil.ResourceNotFound(err) {
		return fmt.Errorf("could not get pgbackrest certificate secret: %v", err)
	}
	missing := err != nil
	if !missing && !pgbackrestCertsExpire(secret) {
		return nil
	}

	c.setProcessName("creating pgbackrest certificates")
	data, err := c.generatePgbackrestCerts()
	if err != nil {
		return fmt.Errorf("could not generate pgbackrest certificates: %v", err)
	}

	if missing {
		secret = &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: c.Namespace},
			Type:       v1.SecretTypeOpaque,
			Data:       data,
		}
	} else {
		secret = secret.DeepCopy()
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}
		for k, v := range data {
			secret.Data[k] = v
		}
	}
	if podsExist {
		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		secret.Annotations[certRenewedAnnotation] = currentTime().UTC().Format(time.RFC3339)
	}

	if missing {
		secret, err = secrets.Create(context.TODO(), secret, metav1.CreateOptions{})
	} else {
		secret, err = secrets.Update(context.TODO(), secret, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("could not store pgbackrest certificates in secret %s/%s: %v", c.Namespace, name, err)
	}
	c.Secrets[secret.UID] = secret
	c.logger.Infof("stored new pgbackrest certificates in secret %s", util.NameFromMeta(secret.ObjectMeta))
	return nil
}

// pgbackrestCertsExpire reports whether a certificate is missing, not readable or close to its expiry.
func pgbackrestCertsExpire(secret *v1.Secret) bool {
	limit := currentTime().Add(certRenewalWindow)
	for _, key := range []string{certAuthoritySecretKey, certClientSecretKey, certRepoSecretKey} {
		var cert Certificate
		if err := cert.UnmarshalText(secret.Data[key]); err != nil || cert.x509.NotAfter.Before(limit) {
			return true
		}
	}
	return false
}

// generatePgbackrestCerts returns a new CA and the certificates of the PostgreSQL pods and of the repo host.
func (c *Cluster) generatePgbackrestCerts() (map[string][]byte, error) {
	// The server verifies its "tls-server-auth" option contains the common
	// name (CN) of the certificate presented by a client. The entire
	// cluster uses a single client certificate so the "tls-server-auth"
	// option can stay the same when PostgreSQL instances and repository
	// hosts are added or removed.
	commonName := c.clientCommonName()
	domain := "." + c.Namespace + ".svc." + c.OpConfig.ClusterDomain
	dnsNames := []string{commonName, "*." + c.clusterName().Name + domain, "*." + c.serviceName(ClusterPods) + domain}

	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	root, err := NewRootCertificateAuthority()
	if err != nil {
		return nil, err
	}
	data := map[string][]byte{"key": []byte(fmt.Sprintf("%x", key))}
	if data[certAuthoritySecretKey], err = certFile(root.Certificate); err != nil {
		return nil, err
	}
	for _, leafKeys := range []struct {
		cert, key string
		server    bool
	}{
		{certClientSecretKey, certClientPrivateKeySecretKey, false},
		{certRepoSecretKey, certRepoPrivateKeySecretKey, true},
	} {
		leaf, err := root.GenerateLeafCertificate(commonName, dnsNames, leafKeys.server)
		if err != nil {
			return nil, err
		}
		if data[leafKeys.cert], err = certFile(leaf.Certificate); err != nil {
			return nil, err
		}
		if data[leafKeys.key], err = certFile(leaf.PrivateKey); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// withCertRenewalAnnotation adds the time of the last certificate renewal to the pod annotations of a cluster with a
// pvc repository.
func (c *Cluster) withCertRenewalAnnotation(spec *cpov1.PostgresSpec, annotations map[string]string) (map[string]string, error) {
	if !specHasPgbackrestPVCRepo(spec) {
		return annotations, nil
	}
	secret, err := c.KubeClient.Secrets(c.Namespace).Get(context.TODO(), c.getPgbackrestCertSecretName(), metav1.GetOptions{})
	if k8sutil.ResourceNotFound(err) {
		return annotations, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not get pgbackrest certificate secret: %v", err)
	}
	renewed := secret.Annotations[certRenewedAnnotation]
	if renewed == "" {
		return annotations, nil
	}
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[certRenewedAnnotation] = renewed
	return annotations, nil
}
