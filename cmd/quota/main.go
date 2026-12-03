// Command quota collects subscription usage and remaining quota for Claude, ChatGPT (Codex),
// Command Code, Ollama Cloud, OpenCode Go and Google Antigravity, using logins already on this machine.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wuhanhao456/quota-cli/internal/provider"
	"github.com/wuhanhao456/quota-cli/internal/render"
)

var version = "dev"

func main() {
	os.Exit(run())
}

func run() int {
	var (
		asJSON   = flag.Bool("json", false, "print machine-readable JSON (for agents and scripts)")
		pngPath  = flag.String("png", "", "also render a dashboard image to this PNG file")
		only     = flag.String("providers", env("QUOTA_PROVIDERS", ""), "providers to query and show, comma-separated: "+ids()+`; "-id" leaves one out, "configured" hides ones not logged in here [$QUOTA_PROVIDERS]`)
		pngOnly  = flag.String("png-providers", env("QUOTA_PNG_PROVIDERS", ""), "providers to draw in the image only (same syntax as --providers); default: the same as the output [$QUOTA_PNG_PROVIDERS]")
		timeout  = flag.Duration("timeout", 20*time.Second, "per-request timeout")
		fromJSON = flag.String("from-json", "", "render a previously saved JSON report instead of fetching")
		showVer  = flag.Bool("version", false, "print version and exit")
		avatar   = flag.String("avatar", env("QUOTA_AVATAR", ""), "portrait for the image (PNG/JPEG path, or \"none\"); default is the built-in Wu [$QUOTA_AVATAR]")
		persona  = flag.String("persona-name", env("QUOTA_PERSONA_NAME", render.DefaultPersona.Name), "name shown in the image [$QUOTA_PERSONA_NAME]")
		tagline  = flag.String("persona-tagline", env("QUOTA_PERSONA_TAGLINE", render.DefaultPersona.Tagline), "motto shown in the image [$QUOTA_PERSONA_TAGLINE]")
		theme    = flag.String("theme", env("QUOTA_THEME", render.DefaultPersona.Theme), "image theme: "+strings.Join(render.Themes, ", ")+" (auto = night from 18:00 to 06:00 local time) [$QUOTA_THEME]")
	)
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: quota [flags]\n\nCollects subscription usage from local logins.\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVer {
		fmt.Println(version)
		return 0
	}

	sel, err := parseSelection(*only)
	if err != nil {
		fmt.Fprintln(os.Stderr, "quota:", err)
		return 2
	}
	pngSel, err := parseSelection(*pngOnly)
	if err != nil {
		fmt.Fprintln(os.Stderr, "quota: --png-providers:", err)
		return 2
	}

	var out render.Output
	if *fromJSON != "" {
		b, err := os.ReadFile(*fromJSON)
		if err == nil {
			err = json.Unmarshal(b, &out)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "quota:", err)
			return 2
		}
	} else {
		selected := sel.providers()
		if len(selected) == 0 {
			fmt.Fprintln(os.Stderr, "quota: --providers selects nothing")
			return 2
		}
		out = render.NewOutput(fetchAll(selected, *timeout))
	}
	out.Providers = sel.reports(out.Providers)

	if *asJSON {
		if err := render.JSON(os.Stdout, out); err != nil {
			fmt.Fprintln(os.Stderr, "quota:", err)
			return 1
		}
	} else {
		render.Text(os.Stdout, out)
	}
	if *pngPath != "" {
		img := out
		img.Providers = pngSel.reports(out.Providers)
		if len(img.Providers) == 0 {
			fmt.Fprintln(os.Stderr, "quota: --png-providers leaves nothing to draw")
			return 2
		}
		if err := render.PNG(*pngPath, img, render.Persona{Avatar: *avatar, Name: *persona, Tagline: *tagline, Theme: *theme}); err != nil {
			fmt.Fprintln(os.Stderr, "quota: writing image:", err)
			return 1
		}
		if !*asJSON {
			fmt.Fprintf(os.Stdout, "\nimage saved to %s\n", *pngPath)
		}
	}

	// Exit 1 only when providers were configured and every one of them failed.
	failed, ok := 0, 0
	for _, r := range out.Providers {
		switch r.Status {
		case "ok":
			ok++
		case "error":
			failed++
		}
	}
	if ok == 0 && failed > 0 {
		return 1
	}
	return 0
}

func fetchAll(ps []provider.Provider, timeout time.Duration) []provider.Report {
	client := &http.Client{Timeout: timeout}
	reports := make([]provider.Report, len(ps))
	var wg sync.WaitGroup
	for i, p := range ps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), max(timeout, p.MinTimeout))
			defer cancel()
			reports[i] = provider.Run(ctx, client, p)
		}()
	}
	wg.Wait()
	return reports
}

func ids() string {
	var s []string
	for _, p := range provider.All() {
		s = append(s, p.ID)
	}
	return strings.Join(s, ",")
}

// env returns the environment variable key, or def when it is unset.
func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}
