package v1

// ClusterStatusUnknown etc : status of a Postgres cluster known to the operator
const (
	ClusterStatusUnknown      = ""
	ClusterStatusCreating     = "Creating"
	ClusterStatusUpdating     = "Updating"
	ClusterStatusUpdateFailed = "UpdateFailed"
	ClusterStatusSyncFailed   = "SyncFailed"
	ClusterStatusAddFailed    = "CreateFailed"
	ClusterStatusRunning      = "Running"
	ClusterStatusStopping     = "Stopping"
	ClusterStatusStopped      = "Stopped"
	ClusterStatusInvalid      = "Invalid"
	ClusterStatusRestoring    = "Restoring"
)

const (
	serviceNameMaxLength   = 63
	clusterNameMaxLength   = serviceNameMaxLength - len("-repl")
	serviceNameRegexString = `^[a-z]([-a-z0-9]*[a-z0-9])?$`
)

// LastMajorUpgradeLogConfigMapSuffix is appended to the cluster name to form
// the ConfigMap that stores the last in-place major version upgrade log.
const LastMajorUpgradeLogConfigMapSuffix = "-last-major-upgrade"

// LifecyclePhase describes the desired lifecycle state of a Postgres cluster.
type LifecyclePhase string

const (
	// LifecyclePhaseStopped scales the cluster down to 0 replicas.
	LifecyclePhaseStopped LifecyclePhase = "stopped"
)
