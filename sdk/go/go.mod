module github.com/opengent7/opengent/sdk/go

go 1.26.9

toolchain go1.27.5

require github.com/oapi-codegen/runtime v1.7.0

require (
	github.com/apapsch/go-jsonmerge/v2 v2.0.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
)

// Security floors for upstream test/tool module graphs, even when their packages
// are not imported here. go mod tidy may prune these explicit version constraints.
require (
	github.com/klauspost/compress v1.18.7 // indirect
	github.com/labstack/echo/v4 v4.15.3 // indirect
	golang.org/x/net v0.60.0 // indirect
)
