package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/wuhanhao456/quota-cli/internal/provider"
)

// selection is a parsed provider list such as "claude,ollama", "-opencode" or "configured".
//
//   - ids (and aliases such as codex or 反重力) pick providers, in the order given;
//   - "-id" leaves a provider out of everything else;
//   - "configured" drops providers that have no login on this machine;
//   - "all" or an empty list means every provider.
type selection struct {
	include        []string
	exclude        map[string]bool
	configuredOnly bool
}

var aliases = map[string]string{
	"codex": "chatgpt", "openai": "chatgpt", "gpt": "chatgpt",
	"opencode-go": "opencode", "opencodego": "opencode",
	"cmd": "commandcode", "command-code": "commandcode",
	"agy": "antigravity", "google": "antigravity", "gemini": "antigravity", "反重力": "antigravity",
	"anthropic": "claude",
}

func canonical(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if a, ok := aliases[id]; ok {
		return a
	}
	return id
}

func parseSelection(spec string) (selection, error) {
	s := selection{exclude: map[string]bool{}}
	known := map[string]bool{}
	for _, p := range provider.All() {
		known[p.ID] = true
	}
	// Accept the Chinese comma and spaces too, since agents and people both type these.
	spec = strings.NewReplacer("，", ",", " ", ",", ";", ",").Replace(spec)
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		switch strings.ToLower(item) {
		case "", "all":
			continue
		case "configured", "available":
			s.configuredOnly = true
			continue
		}
		neg := strings.HasPrefix(item, "-") || strings.HasPrefix(item, "!")
		id := canonical(strings.TrimLeft(item, "-!"))
		if !known[id] {
			return s, fmt.Errorf("unknown provider %q (known: %s, plus \"configured\" and -id to leave one out)", item, ids())
		}
		if neg {
			s.exclude[id] = true
		} else if !slices.Contains(s.include, id) {
			s.include = append(s.include, id)
		}
	}
	return s, nil
}

// wants reports whether id passes the include/exclude lists, ignoring status.
func (s selection) wants(id string) bool {
	if s.exclude[id] {
		return false
	}
	return len(s.include) == 0 || slices.Contains(s.include, id)
}

// providers returns the providers to fetch, in the selection's order.
func (s selection) providers() []provider.Provider {
	var out []provider.Provider
	all := provider.All()
	if len(s.include) == 0 {
		for _, p := range all {
			if s.wants(p.ID) {
				out = append(out, p)
			}
		}
		return out
	}
	for _, id := range s.include {
		for _, p := range all {
			if p.ID == id && s.wants(id) {
				out = append(out, p)
			}
		}
	}
	return out
}

// reports filters and orders fetched reports (or ones loaded from a saved JSON file).
func (s selection) reports(in []provider.Report) []provider.Report {
	keep := func(r provider.Report) bool {
		return s.wants(r.Provider) && !(s.configuredOnly && r.Status == "unconfigured")
	}
	out := []provider.Report{}
	if len(s.include) == 0 {
		for _, r := range in {
			if keep(r) {
				out = append(out, r)
			}
		}
		return out
	}
	for _, id := range s.include {
		for _, r := range in {
			if r.Provider == id && keep(r) {
				out = append(out, r)
			}
		}
	}
	return out
}
