package cluster

import (
	"bytes"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
)

func TestLogNiceDiffHidesSecrets(t *testing.T) {
	container := func(image, password string) v1.Container {
		return v1.Container{Image: image, Env: []v1.EnvVar{{Name: "PGPASSWORD_SUPERUSER", Value: password}}}
	}
	diff := func(old, new interface{}) string {
		var out bytes.Buffer
		logger := logrus.New()
		logger.SetOutput(&out)
		logger.SetLevel(logrus.DebugLevel)
		logNiceDiff(logrus.NewEntry(logger), old, new)
		return out.String()
	}

	out := diff(container("a:1", "old-secret"), container("a:2", "new-secret"))
	assert.Contains(t, out, "a:1")
	assert.Contains(t, out, "a:2")
	assert.NotContains(t, out, "-secret")

	out = diff(container("a:1", "old-secret"), container("a:1", "new-secret"))
	assert.Contains(t, out, "only secret values")
	assert.NotContains(t, out, "-secret")

	assert.Empty(t, diff(container("a:1", "x"), container("a:1", "x")))
}
