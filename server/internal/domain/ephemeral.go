package domain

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

func IsEphemeral(dataClass string) bool {
	return dataClass == DataClassEphemeral
}

func ValidEphemeralOwnerKind(kind string) bool {
	return kind == EphemeralOwnerRuntimeVerification || kind == EphemeralOwnerAgentEval
}

func EphemeralDisallowsAction(action InstanceAction) bool {
	switch action {
	case ActionSnapshot, ActionRebuild, ActionArchive, ActionTransfer, ActionRestore:
		return true
	default:
		return false
	}
}
