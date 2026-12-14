package service

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"clashrev/internal/config"
	"clashrev/internal/core"
	"clashrev/internal/gateway"
	"clashrev/internal/model"
	"clashrev/internal/store"
)

func TestUpdateProxySettingsRejectsInternalPort(t *testing.T) {
	s := &Service{
		cfg:     config.Config{CoreMixedPort: 18787, CoreInternalPort: 18786, CoreMode: model.ProxyModeRule},
		core:    &core.Manager{},
		gateway: gateway.New(gateway.Options{ListenAddr: "127.0.0.1:0", UpstreamAddr: "127.0.0.1:18786"}, nil),
		state:   model.State{Proxy: model.ProxySettings{Port: 18787, Mode: model.ProxyModeRule}},
	}
	port := 18786
	if _, err := s.UpdateProxySettings(ProxySettingsInput{Port: &port}); err == nil {
		t.Fatal("expected 18786 to be rejected")
	}
}

func TestUpdateProxySettingsStoresNormalizedRules(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{
		cfg:      config.Config{CoreMixedPort: 18787, CoreInternalPort: 18786, CoreMode: model.ProxyModeRule},
		store:    st,
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		core:     &core.Manager{},
		gateway:  gateway.New(gateway.Options{ListenAddr: "127.0.0.1:0", UpstreamAddr: "127.0.0.1:18786"}, nil),
		coreKick: make(chan struct{}, 1),
		now:      time.Now,
		state:    model.State{Version: model.StateVersion, Proxy: model.ProxySettings{Port: 18787, Mode: model.ProxyModeRule}},
	}
	rules := []model.ProxyRule{
		{Match: "Example.com:443"},
		{Match: "1.2.3.4", Target: "节点 A"},
	}
	view, err := s.UpdateProxySettings(ProxySettingsInput{Rules: &rules})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Rules) != 2 {
		t.Fatalf("view rules = %#v", view.Rules)
	}
	if view.Rules[0].Match != "example.com:443" || view.Rules[0].Target != model.ProxyTargetDirect {
		t.Fatalf("first view rule = %#v", view.Rules[0])
	}
	if view.Rules[1].Match != "1.2.3.4" || view.Rules[1].Target != "节点 A" {
		t.Fatalf("second view rule = %#v", view.Rules[1])
	}

	loaded, _, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Proxy.Rules) != 2 || loaded.Proxy.Rules[0].Match != "example.com:443" {
		t.Fatalf("persisted rules = %#v", loaded.Proxy.Rules)
	}
}

func TestUpdateProxySettingsRejectsInvalidRule(t *testing.T) {
	s := &Service{
		cfg:     config.Config{CoreMixedPort: 18787, CoreInternalPort: 18786, CoreMode: model.ProxyModeRule},
		core:    &core.Manager{},
		gateway: gateway.New(gateway.Options{ListenAddr: "127.0.0.1:0", UpstreamAddr: "127.0.0.1:18786"}, nil),
		state:   model.State{Proxy: model.ProxySettings{Port: 18787, Mode: model.ProxyModeRule}},
	}
	rules := []model.ProxyRule{{Match: "https://example.com"}}
	if _, err := s.UpdateProxySettings(ProxySettingsInput{Rules: &rules}); err == nil {
		t.Fatal("expected a URL to be rejected")
	}
}
