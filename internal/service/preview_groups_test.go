package service

import (
	"context"
	"strings"
	"testing"

	"clashrev/internal/model"
)

func TestAppendEmptyConfiguredGroups(t *testing.T) {
	profile := model.Profile{
		GroupType: model.GroupTypeURLTest,
		CustomGroups: []model.CustomGroup{
			{Name: "空自定义", Pattern: "nope"},
			{Name: "已有自定义", Pattern: "x"},
		},
		ManualGroups: []model.ManualGroup{
			{Name: "空手动", Type: model.GroupTypeFallback},
			{Name: "已有手动"},
		},
	}
	groups := []model.GroupSummary{
		{Name: "已有自定义", Dimension: "custom", ConfigName: "已有自定义", Nodes: []string{"节点 A"}},
		{Name: "已有手动 2", Dimension: "manual", ConfigName: "已有手动", Nodes: []string{"节点 A"}},
		{Name: "🇭🇰 香港", Dimension: "region", Nodes: []string{"节点 A"}},
	}
	got := appendEmptyConfiguredGroups(profile, groups)
	if len(got) != 5 {
		t.Fatalf("groups = %#v, want 5 entries", got)
	}
	byKey := make(map[string]model.GroupSummary, len(got))
	for _, group := range got {
		key := group.ConfigName
		if key == "" {
			key = group.Name
		}
		byKey[key] = group
	}
	custom := byKey["空自定义"]
	if custom.Dimension != "custom" || !custom.Empty || custom.Type != model.GroupTypeURLTest || len(custom.Nodes) != 0 {
		t.Fatalf("empty custom group = %#v", custom)
	}
	manual := byKey["空手动"]
	if manual.Dimension != "manual" || !manual.Empty || manual.Type != model.GroupTypeFallback || len(manual.Nodes) != 0 {
		t.Fatalf("empty manual group = %#v", manual)
	}
	if len(byKey) != 5 {
		t.Fatalf("unexpected duplicate group keys: %#v", byKey)
	}
	if byKey["已有自定义"].Empty || byKey["已有手动"].Empty {
		t.Fatalf("non-empty groups must not be marked empty: %#v", byKey)
	}
}

func TestAppendEmptyConfiguredGroupsUsesSelectDefaultType(t *testing.T) {
	got := appendEmptyConfiguredGroups(model.Profile{
		CustomGroups: []model.CustomGroup{{Name: "空组", Pattern: "nope"}},
	}, nil)
	if len(got) != 1 || got[0].Type != model.GroupTypeSelect {
		t.Fatalf("groups = %#v, want one select group", got)
	}
}

func TestPreviewShowsEmptyCustomAndManualGroups(t *testing.T) {
	env := newTestEnv(t, "")
	source, err := env.svc.ImportSource(FileSourceInput{
		FileName: "preview-groups.yaml",
		Content: `proxies:
  - name: "🇭🇰 香港 01"
    type: ss
    server: 127.0.0.1
    port: 443
    cipher: aes-128-gcm
    password: test
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	profile, err := env.svc.CreateProfile(ProfileInput{
		Name:      "preview groups",
		SourceIDs: []string{source.ID},
		OnlyAlive: boolPtr(false),
		GroupBy:   []string{model.GroupByRegion},
		GroupType: model.GroupTypeSelect,
		CustomGroups: []model.CustomGroup{
			{Name: "有节点", Pattern: "香港"},
			{Name: "空自定义", Pattern: "新加坡"},
		},
		ManualGroups: []model.ManualGroup{
			{Name: "空手动", Keywords: []string{"不存在"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := env.svc.PreviewProfile(context.Background(), profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]model.GroupSummary, len(preview.Groups))
	for _, group := range preview.Groups {
		key := group.ConfigName
		if key == "" {
			key = group.Name
		}
		byName[key] = group
	}
	custom := byName["空自定义"]
	if !custom.Empty || custom.Dimension != "custom" || len(custom.Nodes) != 0 || custom.ConfigName != "空自定义" {
		t.Fatalf("empty custom group = %#v", custom)
	}
	manual := byName["空手动"]
	if !manual.Empty || manual.Dimension != "manual" || len(manual.Nodes) != 0 || manual.ConfigName != "空手动" {
		t.Fatalf("empty manual group = %#v", manual)
	}
	filled := byName["有节点"]
	if filled.Empty || filled.ConfigName != "有节点" || len(filled.Nodes) != 1 {
		t.Fatalf("non-empty custom group = %#v", filled)
	}
	if _, ok := byName["🇭🇰 香港"]; !ok {
		t.Fatalf("region group missing: %#v", byName)
	}

	yaml, _, err := env.svc.ConfigYAML(context.Background(), profile.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"空自定义", "空手动"} {
		if strings.Contains(string(yaml), name) {
			t.Fatalf("empty group %q leaked into subscription YAML", name)
		}
	}
}
