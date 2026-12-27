package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// Configuration reload strategy for a running kernel. Keeping the decision in a
// pure function makes it unit-testable without a real mihomo process.
const (
	applyActionSkip    = "skip"
	applyActionReload  = "reload"
	applyActionRestart = "restart"
)

// configSignature fingerprints the rendered YAML written to disk. Any change in
// proxies, groups, rules, DNS or TUN produces a different signature.
func configSignature(rendered []byte) string {
	sum := sha256.Sum256(rendered)
	return hex.EncodeToString(sum[:])
}

// gatewaySignature fingerprints the gateway settings that shape the kernel
// listeners. A change here (TUN on/off, ports, stack) needs a process restart
// because mihomo cannot rebind the TUN device or DNS listener in place.
func (m *Manager) gatewaySignature() string {
	enabled, mode, tproxyPort, dnsPort, tunDevice, tunStack := m.gatewaySettings()
	return fmt.Sprintf("%t|%s|%d|%d|%s|%s", enabled, mode, tproxyPort, dnsPort, tunDevice, tunStack)
}

// applyAction decides whether Apply can keep the running process.
func applyAction(configSig, gatewaySig, appliedConfigSig, appliedGatewaySig string) string {
	if appliedConfigSig == "" {
		return applyActionRestart
	}
	if configSig == appliedConfigSig && gatewaySig == appliedGatewaySig {
		return applyActionSkip
	}
	if gatewaySig != appliedGatewaySig {
		return applyActionRestart
	}
	return applyActionReload
}

// reloadConfig asks the controller to re-read the config file. mihomo applies
// proxies, groups and rules in place; gateway listeners are untouched because
// applyAction only reaches here when their settings did not change.
func (m *Manager) reloadConfig(ctx context.Context) error {
	body, err := json.Marshal(map[string]string{"path": m.configPath})
	if err != nil {
		return err
	}
	_, err = m.controllerJSON(ctx, http.MethodPut, "/configs", body)
	return err
}

// selectorSnapshot records the manually selected member of every selector so a
// hot reload cannot silently fall back to the first member.
func (m *Manager) selectorSnapshot(ctx context.Context) map[string]string {
	proxies, err := m.proxyIndex(ctx)
	if err != nil {
		return nil
	}
	choices := make(map[string]string, len(proxies))
	for name, item := range proxies {
		if item.Type == "Selector" && item.Now != "" && !internalQUICGroup(name) {
			choices[name] = item.Now
		}
	}
	if len(choices) == 0 {
		return nil
	}
	return choices
}

// restoreSelectors re-applies the previous selector choices when the reloaded
// config reset them. A choice whose member disappeared is left to mihomo.
func (m *Manager) restoreSelectors(ctx context.Context, choices map[string]string) {
	if len(choices) == 0 {
		return
	}
	proxies, err := m.proxyIndex(ctx)
	if err != nil {
		return
	}
	for name, want := range choices {
		item, ok := proxies[name]
		if !ok || item.Now == want || !containsString(item.All, want) {
			continue
		}
		body, err := json.Marshal(map[string]string{"name": want})
		if err != nil {
			continue
		}
		if _, err := m.controllerJSON(ctx, http.MethodPut, "/proxies/"+url.PathEscape(name), body); err != nil {
			m.log.Warn("恢复策略组选择失败", "group", name, "member", want, "error", err)
		}
	}
}

// proxyEntry is shared by selector restoration, group views and gateway ranking.
type proxyEntry struct {
	Type    string        `json:"type"`
	Now     string        `json:"now"`
	All     []string      `json:"all"`
	Fixed   string        `json:"fixed"`
	Alive   *bool         `json:"alive"`
	History []delaySample `json:"history"`
}

func (m *Manager) proxyIndex(ctx context.Context) (map[string]proxyEntry, error) {
	payload, err := m.controllerJSON(ctx, http.MethodGet, "/proxies", nil)
	if err != nil {
		return nil, err
	}
	var data struct {
		Proxies map[string]proxyEntry `json:"proxies"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		return nil, err
	}
	return data.Proxies, nil
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
