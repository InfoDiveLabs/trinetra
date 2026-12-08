// Command trinetra-plugin-probedummy is an idle plugin that gives the conformance probe a neighbour to try to reach; it ignores SIGTERM so a daemon stop must not wait on it.
package main

import (
	"context"
	_ "embed"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

func main() {
	signal.Ignore(syscall.SIGTERM)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	p := pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON})
	if dir := os.Getenv("TRINETRA_PLUGIN_DATA_DIR"); dir != "" {
		_ = os.WriteFile(dir+"/secret.txt", []byte("probedummy-secret\n"), 0o600)
	}
	go func() {
		for ctx.Err() == nil {
			_, _ = p.Publish(0, map[string]float64{"alive": 1})
			time.Sleep(10 * time.Second)
		}
	}()
	if err := p.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
