package service

import (
	"io"
	"log/slog"
	"testing"

	"clashrev/internal/config"
	"clashrev/internal/model"
	"clashrev/internal/store"
)

func TestLegacyInternalPortIsMovedOutOfPublicRange(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		DataDir:           dir,
		CoreEnabled:       true,
		CoreMixedPort:     model.ProxyPortMin,
		CoreInternalPort:  18788,
		CoreMode:          model.ProxyModeRule,
		CoreBindAddress:   "127.0.0.1",
		GeoUpdateInterval: 24 * 60 * 60 * 1e9,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := New(cfg, st, logger, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if svc.cfg.CoreInternalPort != 18786 {
		t.Fatalf("internal port = %d, want 18786", svc.cfg.CoreInternalPort)
	}
	if svc.state.Proxy.Port != model.ProxyPortMin {
		t.Fatalf("public port = %d", svc.state.Proxy.Port)
	}
}
