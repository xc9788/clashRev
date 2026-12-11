package service

import (
	"testing"

	"clashrev/internal/config"
	"clashrev/internal/core"
	"clashrev/internal/gateway"
	"clashrev/internal/model"
)

func TestUpdateProxySettingsRejectsInternalPort(t *testing.T) {
	s := &Service{
		cfg:     config.Config{CoreMixedPort: 18787, CoreInternalPort: 18788, CoreMode: model.ProxyModeRule},
		core:    &core.Manager{},
		gateway: gateway.New(gateway.Options{ListenAddr: "127.0.0.1:0", UpstreamAddr: "127.0.0.1:18788"}, nil),
		state:   model.State{Proxy: model.ProxySettings{Port: 18787, Mode: model.ProxyModeRule}},
	}
	port := 18788
	if _, err := s.UpdateProxySettings(ProxySettingsInput{Port: &port}); err == nil {
		t.Fatal("expected 18788 to be rejected")
	}
}
