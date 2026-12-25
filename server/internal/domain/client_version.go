package domain

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
)

type ClientVersionEvidence struct {
	State string
	Parts [4]string
}

func ParseClientVersionEvidence(raw string) ClientVersionEvidence {
	if strings.TrimSpace(raw) == "" {
		return ClientVersionEvidence{State: "absent"}
	}
	v, err := versionOf(raw)
	if err != nil || strings.Contains(raw, ",") {
		return ClientVersionEvidence{State: "invalid"}
	}
	return ClientVersionEvidence{State: "valid", Parts: [4]string{
		strconv.FormatUint(v.Major(), 10), strconv.FormatUint(v.Minor(), 10),
		strconv.FormatUint(v.Patch(), 10), v.Prerelease(),
	}}
}

func DecodeClientVersionEvidence(state string, raw []byte) (ClientVersionEvidence, error) {
	e := ClientVersionEvidence{State: state}
	if state == "valid" {
		var parts []*string
		if json.Unmarshal(raw, &parts) != nil || len(parts) != len(e.Parts) {
			return ClientVersionEvidence{}, ErrInvalidVersion
		}
		for i, part := range parts {
			if part == nil {
				return ClientVersionEvidence{}, ErrInvalidVersion
			}
			e.Parts[i] = *part
		}
	} else if raw != nil {
		return ClientVersionEvidence{}, ErrInvalidVersion
	}
	if err := e.Validate(); err != nil {
		return ClientVersionEvidence{}, err
	}
	return e, nil
}

func (e ClientVersionEvidence) MarshalParts() []byte {
	if e.State != "valid" {
		return nil
	}
	b, _ := json.Marshal(e.Parts)
	return b
}

func (e ClientVersionEvidence) Validate() error {
	_, err := e.version()
	return err
}

func (e ClientVersionEvidence) version() (*semver.Version, error) {
	switch e.State {
	case "absent", "invalid":
		if e.Parts != [4]string{} {
			return nil, ErrInvalidVersion
		}
		return nil, nil
	case "valid":
	default:
		return nil, ErrInvalidVersion
	}
	var core [3]uint64
	for i := range core {
		n, err := strconv.ParseUint(e.Parts[i], 10, 64)
		if err != nil || strconv.FormatUint(n, 10) != e.Parts[i] {
			return nil, ErrInvalidVersion
		}
		core[i] = n
	}

	length := len(e.Parts[0])
	if core[2] != 0 {
		length += 1 + len(e.Parts[1]) + 1 + len(e.Parts[2])
	} else if core[1] != 0 {
		length += 1 + len(e.Parts[1])
	}
	if e.Parts[3] != "" {
		length += 1 + len(e.Parts[3])
	}
	if length > semver.MaxVersionLen {
		return nil, ErrInvalidVersion
	}
	v, err := semver.New(core[0], core[1], core[2], "", "").SetPrerelease(e.Parts[3])
	if err != nil {
		return nil, ErrInvalidVersion
	}
	return &v, nil
}

func (e ClientVersionEvidence) MeetsMinimum(minimum string) (bool, error) {
	client, err := e.version()
	if err != nil {
		return false, err
	}
	if e.State == "invalid" {
		return false, ErrInvalidVersion
	}
	if e.State == "absent" || strings.TrimSpace(minimum) == "" {
		return true, nil
	}
	minVersion, err := versionOf(minimum)
	if err != nil {
		return true, nil
	}
	if client == nil {
		return false, ErrInvalidVersion
	}
	return !client.LessThan(minVersion), nil
}
