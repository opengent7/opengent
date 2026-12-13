package domain

// D-144: Ephemeral instance data classes, lease states, and action guardrails.
const (
	DataClassDurable   = "durable"
	DataClassEphemeral = "ephemeral"

	EphemeralOwnerRuntimeVerification = "runtime_verification"
	EphemeralOwnerAgentEval           = "agent_eval"

	EphemeralLeaseActive          = "active"
	EphemeralLeaseDeleting        = "deleting"
	EphemeralLeasePurged          = "purged"
	EphemeralLeaseCleanupRequired = "cleanup_required"
)

// IsEphemeral returns true when an instance's immutable data_class is ephemeral.
func IsEphemeral(dataClass string) bool {
	return dataClass == DataClassEphemeral
}

// ValidEphemeralOwnerKind checks whether kind is a permitted internal ephemeral owner.
func ValidEphemeralOwnerKind(kind string) bool {
	return kind == EphemeralOwnerRuntimeVerification || kind == EphemeralOwnerAgentEval
}

// EphemeralDisallowsAction returns true for durable-only instance actions that
// must be rejected (HTTP 409) on ephemeral instances per D-144.
func EphemeralDisallowsAction(action InstanceAction) bool {
	switch action {
	case ActionSnapshot, ActionRebuild, ActionArchive, ActionTransfer, ActionRestore:
		return true
	default:
		return false
	}
}
