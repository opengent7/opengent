package service

import (
	"reflect"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type sandboxRenewInstanceRow struct {
	inst sqlc.AgentInstance
}

func (r sandboxRenewInstanceRow) Scan(dest ...any) error {
	v := reflect.ValueOf(r.inst)
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}
