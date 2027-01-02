package app

import (
	"context"
	"testing"

	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestEvalTrialProvisionerImplementsBatchInterface(t *testing.T) {
	t.Parallel()
	var prov eval.TrialInstanceProvisioner = evalTrialProvisioner{instances: &service.InstanceService{}}
	batcher, ok := prov.(eval.TrialInstanceBatchProvisioner)
	if !ok {
		t.Fatal("evalTrialProvisioner must implement eval.TrialInstanceBatchProvisioner")
	}
	released, err := batcher.ReleaseTrialInstances(context.Background(), nil, nil, "tnt_1", nil)
	if err != nil || released != 0 {
		t.Fatalf("ReleaseTrialInstances(empty) = (%d, %v), want (0, nil)", released, err)
	}
}
