package main

import (
	"testing"

	"github.com/wuhanhao456/quota-cli/internal/provider"
)

func providerIDs(rs []provider.Report) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Provider)
	}
	return out
}

func TestSelection(t *testing.T) {
	reports := []provider.Report{
		{Provider: "claude", Status: "ok"},
		{Provider: "chatgpt", Status: "error"},
		{Provider: "ollama", Status: "unconfigured"},
		{Provider: "antigravity", Status: "ok"},
	}
	cases := map[string][]string{
		"":                          {"claude", "chatgpt", "ollama", "antigravity"},
		"all":                       {"claude", "chatgpt", "ollama", "antigravity"},
		"反重力，claude":                {"antigravity", "claude"},
		"agy, codex":                {"antigravity", "chatgpt"},
		"-ollama,-codex":            {"claude", "antigravity"},
		"configured":                {"claude", "chatgpt", "antigravity"},
		"configured,-chatgpt":       {"claude", "antigravity"},
		"ollama,claude,-ollama":     {"claude"},
		"claude,claude,ANTIGRAVITY": {"claude", "antigravity"},
	}
	for spec, want := range cases {
		s, err := parseSelection(spec)
		if err != nil {
			t.Fatalf("%q: %v", spec, err)
		}
		got := providerIDs(s.reports(reports))
		if len(got) != len(want) {
			t.Errorf("%q: got %v, want %v", spec, got, want)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%q: got %v, want %v", spec, got, want)
				break
			}
		}
	}
	if _, err := parseSelection("claude,nope"); err == nil {
		t.Error("unknown provider should be an error")
	}
	s, _ := parseSelection("-claude")
	for _, p := range s.providers() {
		if p.ID == "claude" {
			t.Error("excluded provider is still fetched")
		}
	}
	s, _ = parseSelection("ollama,claude")
	if ps := s.providers(); len(ps) != 2 || ps[0].ID != "ollama" {
		t.Errorf("providers = %v", ps)
	}
}
