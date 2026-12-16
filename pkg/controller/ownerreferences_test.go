package controller

import (
	"testing"

	cpov1 "github.com/cybertec-postgresql/cybertec-pg-operator/pkg/apis/cpo.opensource.cybertec.at/v1"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/spec"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util/config"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func TestQueueClusterEventDeleteWithOwnerReferences(t *testing.T) {
	tests := []struct {
		name                  string
		enableOwnerReferences *bool
		expectQueued          bool
	}{
		{
			name:                  "delete annotations enforced when owner references are disabled",
			enableOwnerReferences: util.False(),
			expectQueued:          false,
		},
		{
			name:                  "delete annotations enforced when owner references are unset",
			enableOwnerReferences: nil,
			expectQueued:          false,
		},
		{
			name:                  "delete annotations skipped when owner references are enabled",
			enableOwnerReferences: util.True(),
			expectQueued:          true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			queue := cache.NewFIFO(func(obj interface{}) (string, error) {
				event, ok := obj.(ClusterEvent)
				if !ok {
					return "", assert.AnError
				}
				return queueClusterKey(event.EventType, event.UID), nil
			})
			controller := &Controller{
				opConfig: &config.Config{
					Resources: config.Resources{
						DeleteAnnotationDateKey: "delete-date",
						DeleteAnnotationNameKey: "delete-clustername",
					},
					Workers:               1,
					EnableOwnerReferences: tt.enableOwnerReferences,
				},
				logger:             logrus.New().WithField("test", "queue-cluster-event"),
				clusterWorkers:     make(map[spec.NamespacedName]uint32),
				clusterEventQueues: []*cache.FIFO{queue},
			}

			pg := &cpov1.Postgresql{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "ownerrefs-test",
					Namespace: "default",
					UID:       "ownerrefs-test-uid",
				},
			}

			controller.queueClusterEvent(pg, nil, EventDelete)

			items := queue.List()
			if tt.expectQueued {
				require.Len(t, items, 1)
				event, ok := items[0].(ClusterEvent)
				require.True(t, ok)
				assert.Equal(t, EventDelete, event.EventType)
				assert.Equal(t, pg.UID, event.UID)
			} else {
				assert.Empty(t, items)
			}
		})
	}
}
