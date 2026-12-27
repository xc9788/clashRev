package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ProxyNode is one member of a mihomo proxy group.
type ProxyNode struct {
	Name  string `json:"name"`
	Type  string `json:"type,omitempty"`
	Delay int64  `json:"delay,omitempty"`
	Alive bool   `json:"alive"`
}

// ProxyGroup is a mihomo selector/url-test/fallback/load-balance group.
type ProxyGroup struct {
	Name  string      `json:"name"`
	Type  string      `json:"type"`
	Now   string      `json:"now"`
	All   []string    `json:"all"`
	Nodes []ProxyNode `json:"nodes"`
}

type proxyInfo struct {
	Type    string   `json:"type"`
	Now     string   `json:"now"`
	All     []string `json:"all"`
	History []struct {
		Delay int64 `json:"delay"`
	} `json:"history"`
	Alive bool `json:"alive"`
}

// Groups reads the current kernel group tree through the controller API.
func (m *Manager) Groups(ctx context.Context) ([]ProxyGroup, error) {
	if !m.isRunning() {
		return nil, fmt.Errorf("mihomo 内核未运行")
	}
	body, err := m.controllerJSON(ctx, http.MethodGet, "/proxies", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Proxies map[string]proxyInfo `json:"proxies"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	groups := make([]ProxyGroup, 0, 16)
	for name, info := range payload.Proxies {
		if len(info.All) == 0 || !isGroupType(info.Type) || internalQUICGroup(name) {
			continue
		}
		group := ProxyGroup{Name: name, Type: info.Type, Now: info.Now, All: make([]string, 0, len(info.All))}
		for _, member := range info.All {
			if internalQUICGroup(member) {
				continue
			}
			group.All = append(group.All, member)
			node := ProxyNode{Name: member}
			if memberInfo, ok := payload.Proxies[member]; ok {
				node.Type = memberInfo.Type
				node.Alive = memberInfo.Alive
				if len(memberInfo.History) > 0 {
					node.Delay = memberInfo.History[len(memberInfo.History)-1].Delay
				}
			}
			group.Nodes = append(group.Nodes, node)
		}
		if group.Now == "" && len(group.All) > 0 {
			group.Now = group.All[0]
		}
		groups = append(groups, group)
	}
	sortGroups(groups)
	return groups, nil
}

// SelectNode switches a selector group to the given member.
func (m *Manager) SelectNode(ctx context.Context, group, node string) error {
	if internalQUICGroup(group) || internalQUICGroup(node) {
		return fmt.Errorf("QUIC 探测与选路由网关管理")
	}
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	if err := m.resetQUIC(ctx); err != nil {
		return err
	}
	return m.selectNode(ctx, group, node)
}

func (m *Manager) selectNode(ctx context.Context, group, node string) error {
	if !m.isRunning() {
		return fmt.Errorf("mihomo 内核未运行")
	}
	body, _ := json.Marshal(map[string]string{"name": node})
	_, err := m.controllerJSON(ctx, http.MethodPut, "/proxies/"+url.PathEscape(group), body)
	return err
}

// TestGroup asks mihomo to delay-test every member of a group.
func (m *Manager) TestGroup(ctx context.Context, group, testURL string, timeout time.Duration) (map[string]int64, error) {
	if !m.isRunning() {
		return nil, fmt.Errorf("mihomo 内核未运行")
	}
	if testURL == "" {
		testURL = defaultProbeURL
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	query := url.Values{}
	query.Set("url", testURL)
	query.Set("timeout", fmt.Sprint(timeout.Milliseconds()))
	body, err := m.controllerJSON(ctx, http.MethodGet, "/group/"+url.PathEscape(group)+"/delay?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(raw))
	for name, value := range raw {
		var delay int64
		if err := json.Unmarshal(value, &delay); err == nil {
			out[name] = delay
			continue
		}
		var object struct {
			Delay int64 `json:"delay"`
		}
		if err := json.Unmarshal(value, &object); err == nil {
			out[name] = object.Delay
		}
	}
	return out, nil
}

func (m *Manager) controllerJSON(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	requestCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(requestCtx, method, "http://"+m.controller+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mihomo 控制器返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(payload)))
	}
	return payload, nil
}

func isGroupType(typ string) bool {
	switch typ {
	case "Selector", "URLTest", "Fallback", "LoadBalance", "Relay":
		return true
	default:
		return false
	}
}

func sortGroups(groups []ProxyGroup) {
	for i := 1; i < len(groups); i++ {
		for j := i; j > 0 && groups[j].Name < groups[j-1].Name; j-- {
			groups[j], groups[j-1] = groups[j-1], groups[j]
		}
	}
}
