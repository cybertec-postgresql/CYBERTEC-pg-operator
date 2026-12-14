package cluster

import "testing"

func TestZeroInstancesSkipLeaderWait(t *testing.T) {
	c := &Cluster{}
	c.OpConfig.EnableDBAccess = true
	c.OpConfig.MinInstances = -1
	c.OpConfig.MaxInstances = -1
	c.Spec.NumberOfInstances = 0
	ready, err := c.readyForDBSync(&c.Spec)
	if err != nil || ready {
		t.Fatalf("expected no database sync for zero instances, got ready=%v err=%v", ready, err)
	}
}
