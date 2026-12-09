package main

import (
	"context"
	_ "embed"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

func settingsFrom(c pluginsdk.Config) settings {
	return settings{listen: c.String("listen"), token: c.String("token"), origins: splitList(c.String("allowed_origins"))}
}

func validateSettings(c pluginsdk.Config) pluginsdk.FieldErrors {
	errs := pluginsdk.FieldErrors{}
	_, port, err := net.SplitHostPort(c.String("listen"))
	if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 0 || n > 65535 {
		errs["listen"] = "must be host:port, for example 127.0.0.1:9471"
	}
	if c.String("token") == "" {
		errs["token"] = "required: clients send it as a bearer token"
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

func newPlugin() (*pluginsdk.Plugin, *server) {
	p := pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON})
	srv := newServer(p, func(state, msg string) { _ = p.ReportStatus(state, msg) })
	p.HandleValidateConfig(validateSettings)
	p.OnConfig(func(c pluginsdk.Config) { srv.apply(settingsFrom(c)) })
	return p, srv
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	p, srv := newPlugin()
	defer srv.close()
	if err := p.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
