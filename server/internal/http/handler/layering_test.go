package handler

import (
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"testing"

	"golang.org/x/tools/go/packages"
)

var storeTypePkgs = map[string]bool{
	"github.com/opengent7/opengent/server/internal/store/sqlc": true,
	"github.com/jackc/pgx/v5/pgtype":                           true,
}

func TestHandlerDoesNotUseStoreTypes(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("static go/packages type check runs in non-race go test")
	}
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo}
	if integrationBuildTagEnabled {
		cfg.BuildFlags = []string{"-tags=integration"}
	}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatalf("load handler package: %v", err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("handler package has load errors")
	}
	uses := map[string]map[string]bool{}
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
		what := make([]string, 0, len(uses[f]))
		for w := range uses[f] {
			what = append(what, w)
		}
		sort.Strings(what)
		t.Errorf("%s uses store types %v: return a service view type instead (see service.InstanceView)", f, what)
	}
}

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
