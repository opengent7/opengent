package domain

import "strings"

type CapabilityRevocation struct {
	RunOpID            string `json:"run_op_id"`
	BootEpoch          string `json:"boot_epoch"`
	ConfigSeq          int64  `json:"config_seq"`
	PolicyGeneration   int64  `json:"policy_generation"`
	CapabilityRevision int64  `json:"capability_revision"`
}

func (r CapabilityRevocation) Valid() bool {
	return r.RunOpID != "" && strings.TrimSpace(r.RunOpID) == r.RunOpID &&
		!strings.HasPrefix(r.RunOpID, "boot:") && r.BootEpoch != "" &&
		strings.TrimSpace(r.BootEpoch) == r.BootEpoch &&
		r.ConfigSeq > 0 && r.PolicyGeneration > 0 && r.CapabilityRevision >= 0
}
