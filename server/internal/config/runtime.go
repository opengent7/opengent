package config

import "os"

func HasExplicitGOMEMLIMIT() bool {
	// external: Go runtime treats empty GOMEMLIMIT as unset and any non-empty value
	// (including "off" and max int64) as an explicit operator configuration.
	v, ok := os.LookupEnv("GOMEMLIMIT")
	return ok && v != ""
}
