package docker

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/volume"

	"github.com/opengent7/opengent/server/internal/provider"
)

func TestNodeProtectionContract(t *testing.T) {
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.52/volumes/og-ins_data-home" && r.URL.Path != "/v1.52/volumes/og-ins_data-workspace" && r.URL.Path != "/v1.52/containers/og-ins_data/json" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}), Options{})
	node, ok := any(p).(interface {
		EnsureWithDataProtection(context.Context, Spec, int32, string, bool) (string, bool, error)
		SupportsInPlaceIdentityRepair() bool
	})
	if !ok || !node.SupportsInPlaceIdentityRepair() {
		t.Fatal("Docker provider lacks protected ensure or in-place identity capability")
	}
	spec := Spec{InstanceID: "ins_data", TenantID: "tnt_data", Image: "img:tag"}
	for _, tc := range []struct {
		gen            int32
		owner          string
		create, repair bool
	}{{-1, "op_data", true, false}, {0, "", true, false}, {0, "op_x.3", false, false}, {0, "op_data", true, true}, {0, "op_data", false, false}} {
		spec.InPlaceIdentityRepair = tc.repair
		id, verified, err := node.EnsureWithDataProtection(t.Context(), spec, tc.gen, tc.owner, tc.create)
		if !errors.Is(err, provider.ErrDataAuthorization) || verified || id != "" {
			t.Fatalf("invalid/missing grant %+v: id=%q verified=%t err=%v", tc, id, verified, err)
		}
	}
}

func TestDataPairRejectsReplacementAndMissingEvidence(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{
		{"owner", LabelDataOwnerOpID, "other"},
		{"generation", LabelDataGeneration, "1"},
		{"role", LabelDataKind, "home"},
		{"pair", LabelDataPair, "other"},
		{"missing pair", LabelDataPair, ""},
		{"protection", LabelDataProtected, "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &dataGrant{owner: "op_data", generation: 0, pair: "both"}
			spec := Spec{InstanceID: "ins_data", data: d}
			var pair [2]volume.Volume
			for i := range pair {
				pair[i].Labels = map[string]string{LabelDataKind: dataKinds[i]}
				d.label(pair[i].Labels)
			}
			if err := verifyVolumePair(spec, pair, nil); err != nil {
				t.Fatal(err)
			}
			pair[1].Labels[tc.key] = tc.value
			if !errors.Is(verifyVolumePair(spec, pair, nil), provider.ErrDataAuthorization) {
				t.Fatal("replacement accepted")
			}
		})
	}
}

func TestLegacyAdoptionRequiresLiveManagedPairEvidence(t *testing.T) {
	spec := Spec{InstanceID: "ins_data", data: &dataGrant{owner: "op_data"}}
	pair := [2]volume.Volume{{CreatedAt: "first"}, {CreatedAt: "second"}}
	if err := verifyVolumePair(spec, pair, nil); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatal("adopted legacy data by name")
	}
	c := container.InspectResponse{Config: &container.Config{}, Mounts: []container.MountPoint{
		{Type: mount.TypeVolume, Name: homeVolume(spec.InstanceID), Destination: "/home/agent", RW: true},
		{Type: mount.TypeVolume, Name: workVolume(spec.InstanceID), Destination: "/workspace", RW: true},
	}}
	if err := verifyVolumePair(spec, pair, &c); err != nil {
		t.Fatal(err)
	}
	if err := requireDataMounts(c, spec, true); err != nil {
		t.Fatal(err)
	}
	pair[0].CreatedAt = "replaced"
	if err := verifyVolumePair(spec, pair, &c); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatal("changed legacy volume accepted")
	}
	c.Mounts[1].Name = homeVolume(spec.InstanceID)
	if err := requireDataMounts(c, spec, true); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatal("wrong mount accepted")
	}
	c.Mounts = c.Mounts[:1]
	if err := requireDataMounts(c, spec, true); !errors.Is(err, provider.ErrDataAuthorization) {
		t.Fatal("missing mount accepted")
	}
}
