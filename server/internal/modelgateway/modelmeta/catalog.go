//go:generate go run ../../tools/modelmetagen bundled/api.json.gz bundled/catalog.bin.gz

package modelmeta

import (
	_ "embed"
	"sync"

	"github.com/opengent7/opengent/server/internal/modelgateway/modelmeta/codec"
)

//go:embed bundled/catalog.bin.gz
var bundledGzip []byte

type Meta = codec.Meta

var (
	indexOnce sync.Once
	indexInst *codec.Index
)

func SameModel(id string) string {
	return codec.SameModel(id)
}

func loadIndex() *codec.Index {
	indexOnce.Do(func() {
		indexInst = buildIndex(bundledGzip)
	})
	return indexInst
}

func buildIndex(gz []byte) *codec.Index {
	idx, err := codec.Decode(gz)
	if err != nil {
		return &codec.Index{}
	}
	return idx
}

func Stats() (providers, models int) {
	return loadIndex().Stats()
}

func Lookup(providerHint, backendModel string) (Meta, bool) {
	return loadIndex().Lookup(providerHint, backendModel)
}
