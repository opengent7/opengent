package handler

import (
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"testing"

	"golang.org/x/tools/go/packages"
)

// storeTypePkgs 是 handler 不应接触的包：store 的行类型与 pgx 的可空类型只在 service 与 store 内部使用（AGENTS.md §3.2）。
var storeTypePkgs = map[string]bool{
	"github.com/opengent7/opengent/server/internal/store/sqlc": true,
	"github.com/jackc/pgx/v5/pgtype":                           true,
}

// storeTypeAllowlist 是尚未迁移的文件。depguard 只检查 import，这里还能发现经 service 类型间接用到的行类型
// （嵌入的行、类型为行或 pgtype 的字段）。迁移一个领域就删掉对应的文件；不要再往列表里添加。
var storeTypeAllowlist = map[string]bool{
	"audit_log.go":            true,
	"branding.go":             true,
	"break_glass.go":          true,
	"capability.go":           true,
	"catalog.go":              true,
	"custom_image.go":         true,
	"custom_image_scan.go":    true,
	"desktop_release.go":      true,
	"egress.go":               true,
	"handler.go":              true,
	"instance.go":             true,
	"instance_class.go":       true,
	"instance_image.go":       true,
	"lifecycle_policy.go":     true,
	"me.go":                   true,
	"member.go":               true,
	"model_gateway.go":        true,
	"model_provider.go":       true,
	"model_route_group.go":    true,
	"model_virtual_key.go":    true,
	"notification.go":         true,
	"platform.go":             true,
	"pool_grant.go":           true,
	"project.go":              true,
	"relay_settings.go":       true,
	"runtime_rollout.go":      true,
	"runtime_verification.go": true,
	"secret.go":               true,
	"service_account.go":      true,
	"signup.go":               true,
	"store_compat.go":         true,
	"target.go":               true,
	"tenant.go":               true,
	"tenant_domain.go":        true,
}

// TestHandlerDoesNotUseStoreTypes 要求 handler 只经 service 自有的类型取数据。
func TestHandlerDoesNotUseStoreTypes(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatalf("load handler package: %v", err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("handler package has load errors")
	}
	uses := map[string]map[string]bool{} // file -> 涉及的类型或字段
	for _, pkg := range pkgs {
		record := func(pos token.Pos, what string) {
			file := filepath.Base(pkg.Fset.Position(pos).Filename)
			if uses[file] == nil {
				uses[file] = map[string]bool{}
			}
			uses[file][what] = true
		}
		check := func(id token.Pos, obj types.Object) {
			if obj == nil {
				return
			}
			if p := obj.Pkg(); p != nil && storeTypePkgs[p.Path()] {
				record(id, p.Name()+"."+obj.Name())
				return
			}
			if v, ok := obj.(*types.Var); ok {
				if name := storeTypeIn(v.Type(), map[types.Type]bool{}); name != "" {
					record(id, obj.Name()+" ("+name+")")
				}
			}
		}
		for id, obj := range pkg.TypesInfo.Uses {
			check(id.Pos(), obj)
		}
		for id, obj := range pkg.TypesInfo.Defs {
			check(id.Pos(), obj)
		}
	}

	files := make([]string, 0, len(uses))
	for f := range uses {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, f := range files {
		if storeTypeAllowlist[f] {
			continue
		}
		what := make([]string, 0, len(uses[f]))
		for w := range uses[f] {
			what = append(what, w)
		}
		sort.Strings(what)
		t.Errorf("%s uses store types %v: return a service view type instead (see service.InstanceView)", f, what)
	}
	for f := range storeTypeAllowlist {
		if uses[f] == nil {
			t.Logf("%s no longer uses store types; remove it from storeTypeAllowlist", f)
		}
	}
}

// storeTypeIn 返回 t 中出现的第一个 store 类型名（只看类型本身、指针、切片、映射与 service 结构体的字段，
// 不展开 store 包以外的命名类型的方法）；没有时返回空。
func storeTypeIn(t types.Type, seen map[types.Type]bool) string {
	if seen[t] {
		return ""
	}
	seen[t] = true
	switch tt := t.(type) {
	case *types.Named:
		if p := tt.Obj().Pkg(); p != nil && storeTypePkgs[p.Path()] {
			return p.Name() + "." + tt.Obj().Name()
		}
		if args := tt.TypeArgs(); args != nil {
			for i := range args.Len() {
				if n := storeTypeIn(args.At(i), seen); n != "" {
					return n
				}
			}
		}
		return ""
	case *types.Pointer:
		return storeTypeIn(tt.Elem(), seen)
	case *types.Slice:
		return storeTypeIn(tt.Elem(), seen)
	case *types.Array:
		return storeTypeIn(tt.Elem(), seen)
	case *types.Map:
		if n := storeTypeIn(tt.Key(), seen); n != "" {
			return n
		}
		return storeTypeIn(tt.Elem(), seen)
	}
	return ""
}
