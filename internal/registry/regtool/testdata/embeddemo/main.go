package main

import (
	"context"
	_ "embed"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

func main() {
	_ = pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}).Run(context.Background())
}
