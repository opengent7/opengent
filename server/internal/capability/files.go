package capability

import "github.com/opengent7/opengent/server/internal/capability/archive"

type Files = archive.Files

type File = archive.File

const (
	MaxPackageBytes      = archive.MaxPackageBytes
	MaxUncompressedBytes = archive.MaxUncompressedBytes
	MaxFiles             = archive.MaxFiles
)

var ErrInvalidPackage = archive.ErrInvalidPackage

func FromZip(b []byte) (Files, error) { return archive.FromZip(b) }

func invalid(format string, args ...any) error { return archive.Invalid(format, args...) }

func cleanPath(p string) (string, error) { return archive.CleanPath(p) }
