package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type InstanceClassView struct {
	ID                 string
	Key                string
	Name               string
	CPUMillis          int64
	MemoryBytes        int64
	DiskBytes          int64
	SandboxLevel       string
	AllowedTargetTypes []string
	AllowedProjectIDs  []string
	Default            bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func newInstanceClassView(c sqlc.InstanceClass) InstanceClassView {
	return InstanceClassView{
		ID: c.ID, Key: c.Key, Name: c.Name, CPUMillis: c.CpuMillis, MemoryBytes: c.MemoryBytes, DiskBytes: c.DiskBytes,
		SandboxLevel: c.SandboxLevel, AllowedTargetTypes: c.AllowedTargetTypes, AllowedProjectIDs: c.AllowedProjectIds,
		Default: c.IsDefault, CreatedAt: c.CreatedAt.Time.UTC(), UpdatedAt: c.UpdatedAt.Time.UTC(),
	}
}

func newInstanceClassViews(rows []sqlc.InstanceClass) []InstanceClassView {
	out := make([]InstanceClassView, 0, len(rows))
	for _, r := range rows {
		out = append(out, newInstanceClassView(r))
	}
	return out
}
