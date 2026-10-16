package domain

import (
	"fmt"
	"testing"
)

func TestEffectiveModeCases(t *testing.T) {
	tenantSkill := CapabilityEntry{Type: CapabilitySkill, Scope: "tenant", Status: CapabilityActive, Published: true}
	tenantPlugin := CapabilityEntry{Type: CapabilityPlugin, Scope: "tenant", Status: CapabilityActive, Published: true}
	projSkill := CapabilityEntry{Type: CapabilitySkill, Scope: "project", ProjectID: "p1", Status: CapabilityActive, Published: true}
	cases := []struct {
		name string
		e    CapabilityEntry
		p    string
		m    CapabilityModes
		want string
	}{
		{"tenant skill defaults to default", tenantSkill, "p1", CapabilityModes{}, ModeDefault},
		{"tenant plugin defaults to optional", tenantPlugin, "p1", CapabilityModes{}, ModeOptional},
		{"tenant mode applies", tenantSkill, "p1", CapabilityModes{Tenant: ModeOptional}, ModeOptional},
		{"project overrides tenant", tenantPlugin, "p1", CapabilityModes{Tenant: ModeOptional, Project: ModeDefault}, ModeDefault},
		{"project disables tenant entry", tenantSkill, "p1", CapabilityModes{Tenant: ModeDefault, Project: ModeDisabled}, ModeDisabled},
		{"project entry in its project", projSkill, "p1", CapabilityModes{Project: ModeOptional}, ModeOptional},
		{"project entry default", projSkill, "p1", CapabilityModes{}, ModeDefault},
		{"project entry elsewhere", projSkill, "p2", CapabilityModes{Project: ModeDefault}, ModeDisabled},
		{"project entry cannot be disabled by mode", projSkill, "p1", CapabilityModes{Project: ModeDisabled}, ModeDefault},
	}
	for _, c := range cases {
		if got := EffectiveMode(c.e, c.p, c.m); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestMemberVisibleInProject(t *testing.T) {
	tenant := CapabilityEntry{Type: CapabilitySkill, Scope: "tenant"}
	project := CapabilityEntry{Type: CapabilitySkill, Scope: "project", ProjectID: "p1"}
	tests := []struct {
		name           string
		entry          CapabilityEntry
		projectID      string
		modes          CapabilityModes
		projectManager bool
		want           bool
	}{
		{name: "tenant capability enabled for member", entry: tenant, projectID: "p1", want: true},
		{name: "tenant capability disabled for member", entry: tenant, projectID: "p1", modes: CapabilityModes{Project: ModeDisabled}},
		{name: "tenant capability disabled remains manageable", entry: tenant, projectID: "p1", modes: CapabilityModes{Project: ModeDisabled}, projectManager: true, want: true},
		{name: "project capability in same project", entry: project, projectID: "p1", want: true},
		{name: "project capability in another project", entry: project, projectID: "p2"},
		{name: "manager cannot expose another project capability", entry: project, projectID: "p2", projectManager: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MemberVisibleInProject(tt.entry, tt.projectID, tt.modes, tt.projectManager); got != tt.want {
				t.Fatalf("MemberVisibleInProject() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestInstanceEnabledAllCombinations 覆盖作用域 × 租户层 × 项目层 × 状态 × 是否发布 × 成员设置的全部组合（需求文档 §9.8）。
func TestInstanceEnabledAllCombinations(t *testing.T) {
	yes, no := true, false
	members := []*bool{nil, &yes, &no}
	type scope struct {
		name      string
		entry     CapabilityEntry
		inProject bool
	}
	scopes := []scope{
		{"tenant skill", CapabilityEntry{Type: CapabilitySkill, Scope: "tenant"}, true},
		{"tenant plugin", CapabilityEntry{Type: CapabilityPlugin, Scope: "tenant"}, true},
		{"own project mcp", CapabilityEntry{Type: CapabilityMCP, Scope: "project", ProjectID: "p1"}, true},
		{"other project skill", CapabilityEntry{Type: CapabilitySkill, Scope: "project", ProjectID: "p2"}, false},
	}
	n := 0
	for _, sc := range scopes {
		for _, tm := range []string{"", ModeDefault, ModeOptional} {
			for _, pm := range []string{"", ModeDefault, ModeOptional, ModeDisabled} {
				for _, status := range []string{CapabilityActive, CapabilityDisabled, CapabilityBlocked} {
					for _, published := range []bool{true, false} {
						for _, member := range members {
							e := sc.entry
							e.Status, e.Published = status, published
							m := CapabilityModes{Tenant: tm, Project: pm}
							got := InstanceEnabled(e, "p1", m, member)
							want := expectEnabled(sc.entry.Scope, sc.entry.Type, sc.inProject, tm, pm, status, published, member)
							if got != want {
								t.Errorf("%s tenant=%q project=%q status=%s published=%v member=%v: got %v, want %v",
									sc.name, tm, pm, status, published, fmtBool(member), got, want)
							}
							n++
						}
					}
				}
			}
		}
	}
	if n != 4*3*4*3*2*3 {
		t.Fatalf("combinations: %d", n)
	}
}

// expectEnabled 按需求文档的文字规则独立计算期望值。
func expectEnabled(scope, typ string, inProject bool, tm, pm, status string, published bool, member *bool) bool {
	if !inProject || status != CapabilityActive || !published {
		return false
	}
	mode := ""
	if scope == "tenant" {
		if pm == ModeDisabled {
			return false // 项目停用的租户公用条目不显示，成员也不能打开
		}
		mode = pm
		if mode == "" {
			mode = tm
		}
	} else if pm == ModeDefault || pm == ModeOptional {
		mode = pm
	}
	if mode == "" {
		mode = ModeDefault
		if typ == CapabilityPlugin {
			mode = ModeOptional
		}
	}
	if member != nil {
		return *member // 成员始终可以开关，管理员不能强制
	}
	return mode == ModeDefault
}

func fmtBool(b *bool) string {
	if b == nil {
		return "unset"
	}
	return fmt.Sprint(*b)
}

func TestValidAssignment(t *testing.T) {
	tenant := CapabilityEntry{Scope: "tenant"}
	project := CapabilityEntry{Scope: "project", ProjectID: "p1"}
	cases := []struct {
		e            CapabilityEntry
		projectLevel bool
		mode         string
		ok           bool
	}{
		{tenant, false, ModeDefault, true},
		{tenant, false, ModeOptional, true},
		{tenant, false, ModeDisabled, false},
		{tenant, false, ModeInherit, false},
		{tenant, true, ModeDisabled, true},
		{tenant, true, ModeInherit, true},
		{project, false, ModeDefault, false},
		{project, true, ModeOptional, true},
		{project, true, ModeDisabled, false},
		{tenant, true, "always", false},
	}
	for _, c := range cases {
		if err := ValidAssignment(c.e, c.projectLevel, c.mode); (err == nil) != c.ok {
			t.Errorf("%s project=%v %s: err=%v", c.e.Scope, c.projectLevel, c.mode, err)
		}
	}
}

func TestCapabilityNamesAndAgents(t *testing.T) {
	for _, n := range []string{"code-review", "a", "jira2"} {
		if !ValidCapabilityName(n) {
			t.Errorf("%q should be valid", n)
		}
	}
	for _, n := range []string{"", "Code", "-x", "a_b", "../x"} {
		if ValidCapabilityName(n) {
			t.Errorf("%q should be invalid", n)
		}
	}
	got, err := NormalizeAgents([]string{"codex", "claude-code", "codex"})
	if err != nil || len(got) != 2 || got[0] != "claude-code" {
		t.Fatalf("normalize: %v %v", got, err)
	}
	if _, err := NormalizeAgents([]string{"vim"}); err == nil {
		t.Fatal("unknown agent must be rejected")
	}
}
