package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ploeg-hq/ploeg/pkg/computertunnel"
)

// runComputerTunnel is the only way out of a Run pod on a person's own
// computer (ADR-0232).
func runComputerTunnel(log *slog.Logger) error {
	cfg, err := computertunnel.ParseConfig(os.Getenv("PLOEG_TUNNEL_RELAY_URL"), os.Getenv("PLOEG_TUNNEL_TICKET"))
	if err != nil {
		return err
	}
	cfg.Log = log
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return computertunnel.Serve(ctx, cfg)
}
