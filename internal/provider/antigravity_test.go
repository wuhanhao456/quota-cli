package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"testing"
)

const agyReport = `Loading...
{
  "status": "SUCCESS",
  "command": {
    "name": "usage",
    "data": {
      "groups": [
        {"name": "Gemini Models", "buckets": [
          {"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.86, "reset_time": "2026-09-17T18:40:27Z"},
          {"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 0.95, "reset_time": "2026-09-13T03:48:04Z"}
        ]},
        {"name": "Claude and GPT models", "buckets": [
          {"id": "3p-weekly", "window": "weekly", "remaining_fraction": 0.25},
          {"id": "3p-5h", "window": "5h", "disabled": true, "remaining_fraction": 1.0},
          {"id": "3p-daily", "window": "daily"}
        ]}
      ]
    }
  }
}`

func existingFile(t *testing.T) string {
	p, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func stubAntigravity(t *testing.T, servers []agServer, agy func(context.Context, string) ([]byte, error)) {
	t.Helper()
	oldFind, oldRun := findAntigravityServers, runAgyUsage
	findAntigravityServers = func() []agServer { return servers }
	runAgyUsage = agy
	t.Cleanup(func() { findAntigravityServers, runAgyUsage = oldFind, oldRun })
}

func TestAntigravityCLIReport(t *testing.T) {
	t.Setenv("ANTIGRAVITY_SOURCE", "")
	t.Setenv("ANTIGRAVITY_CLI_PATH", existingFile(t)) // the run itself is stubbed
	stubAntigravity(t, nil, func(context.Context, string) ([]byte, error) { return []byte(agyReport), nil })

	r := Run(context.Background(), http.DefaultClient, Provider{ID: "antigravity", Name: "Antigravity", Fetch: fetchAntigravity})
	if r.Status != "ok" || r.Source != "agy" {
		t.Fatalf("status %s source %s err %s", r.Status, r.Source, r.Error)
	}
	if len(r.Windows) != 3 {
		t.Fatalf("windows = %+v", r.Windows)
	}
	if r.Windows[0].ID != "gemini_5h" || r.Windows[0].Label != "Gemini Session (5h)" {
		t.Fatalf("first window = %+v (5h should come before weekly)", r.Windows[0])
	}
	w := window(t, r, "3p_weekly")
	if w.Label != "Claude + GPT Weekly" || w.UsedPercent != 75 || w.ResetsAt != nil {
		t.Fatalf("3p weekly = %+v", w)
	}
	if g := window(t, r, "gemini_weekly"); g.ResetsAt == nil || int(g.UsedPercent+0.5) != 14 {
		t.Fatalf("gemini weekly = %+v", g)
	}
}

func TestAntigravityCLIFailure(t *testing.T) {
	t.Setenv("ANTIGRAVITY_SOURCE", "cli")
	t.Setenv("ANTIGRAVITY_CLI_PATH", existingFile(t))
	stubAntigravity(t, nil, func(context.Context, string) ([]byte, error) {
		return []byte(`{"status":"ERROR","command":{"name":"usage"}}`), nil
	})
	r := Run(context.Background(), http.DefaultClient, Provider{ID: "antigravity", Fetch: fetchAntigravity})
	if r.Status != "error" {
		t.Fatalf("status = %s (%s)", r.Status, r.Error)
	}
}

func TestAntigravityUnconfigured(t *testing.T) {
	t.Setenv("ANTIGRAVITY_SOURCE", "")
	t.Setenv("ANTIGRAVITY_CLI_PATH", "")
	stubAntigravity(t, nil, func(context.Context, string) ([]byte, error) { return nil, errors.New("not called") })
	r := Run(context.Background(), http.DefaultClient, Provider{ID: "antigravity", Fetch: fetchAntigravity})
	if r.Status != "unconfigured" {
		t.Fatalf("status = %s (%s)", r.Status, r.Error)
	}
}

func TestAntigravityLocalServer(t *testing.T) {
	var sawToken string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawToken = r.Header.Get("X-Codeium-Csrf-Token")
		switch r.URL.Path {
		case agQuotaSummary:
			w.Write([]byte(`{"response":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-5h","window":"5h","remaining":{"remainingFraction":0.4},"resetTime":"2026-09-13T03:48:04Z"}]}]}}`))
		case agUserStatus:
			w.Write([]byte(`{"userStatus":{"email":"me@example.com","planStatus":{"planInfo":{"planName":"Pro"}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())

	t.Setenv("ANTIGRAVITY_SOURCE", "local")
	stubAntigravity(t, []agServer{{pid: 1, csrf: "tok", ports: []int{port}}}, nil)
	r := Run(context.Background(), http.DefaultClient, Provider{ID: "antigravity", Fetch: fetchAntigravity})
	if r.Status != "ok" || r.Account != "me@example.com" || r.Plan != "Pro" || r.Source != "local" {
		t.Fatalf("report = %+v", r)
	}
	if sawToken != "tok" {
		t.Fatalf("csrf token = %q", sawToken)
	}
	if w := window(t, r, "gemini_5h"); w.UsedPercent != 60 {
		t.Fatalf("window = %+v", w)
	}
}

func TestAntigravityUserStatusFallback(t *testing.T) {
	var doc map[string]any
	json.Unmarshal([]byte(`{"userStatus":{"email":"a@b.c","userTier":{"name":"Free"},"cascadeModelConfigData":{"clientModelConfigs":[
	  {"label":"Gemini 3 Pro (High)","modelOrAlias":{"model":"M1"},"quotaInfo":{"remainingFraction":0.7,"resetTime":"2026-09-13T03:48:04Z"}},
	  {"label":"Gemini 3 Flash","modelOrAlias":{"model":"M2"},"quotaInfo":{"remainingFraction":0.5}},
	  {"label":"Gemini 2.5 Flash Lite","modelOrAlias":{"model":"M3"},"quotaInfo":{"remainingFraction":0.0}},
	  {"label":"Claude Sonnet 4.5","modelOrAlias":{"model":"M4"},"quotaInfo":{"remainingFraction":1}},
	  {"label":"GPT-OSS 120B","modelOrAlias":{"model":"M5"},"quotaInfo":{"remainingFraction":0.9}}
	]}}}`), &doc)
	r, err := antigravityStatusReport(doc)
	if err != nil {
		t.Fatal(err)
	}
	if r.Plan != "Free" || r.Account != "a@b.c" || len(r.Windows) != 2 {
		t.Fatalf("report = %+v", r)
	}
	if r.Windows[0].UsedPercent != 50 || r.Windows[1].UsedPercent < 9.9 || r.Windows[1].UsedPercent > 10.1 {
		t.Fatalf("windows = %+v", r.Windows)
	}
}

func TestParseAntigravityCommand(t *testing.T) {
	cases := []struct {
		cmd string
		ok  bool
	}{
		{"/usr/share/antigravity/resources/app/extensions/antigravity/bin/language_server_linux_x64 --csrf_token abc --extension_server_port 4321 --app_data_dir antigravity", true},
		{`C:\Users\me\AppData\Local\Programs\Antigravity\resources\app\extensions\antigravity\bin\language_server_windows_x64.exe --csrf_token=abc`, true},
		{"/usr/bin/language_server --csrf_token abc", false},                   // not Antigravity
		{"/opt/antigravity/language_server --app_data_dir antigravity", false}, // desktop server without a token
	}
	for _, c := range cases {
		s, ok := parseAntigravityCommand(7, c.cmd)
		if ok != c.ok {
			t.Errorf("%q: ok = %v", c.cmd, ok)
		}
		if ok && s.csrf != "abc" {
			t.Errorf("%q: csrf = %q", c.cmd, s.csrf)
		}
	}
	s, _ := parseAntigravityCommand(7, cases[0].cmd)
	if s.extPort != 4321 {
		t.Errorf("extension port = %d", s.extPort)
	}
}

func TestParseListeners(t *testing.T) {
	tcp := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:A3B1 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 555 1 0000000000000000 100 0 0 10 0
   1: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 666 1 0000000000000000 100 0 0 10 0
   2: 0100007F:A3B2 0100007F:1F90 01 00000000:00000000 00:00000000 00000000  1000        0 555 1 0000000000000000 100 0 0 10 0
`
	if got := parseProcNetTCP(tcp, map[string]bool{"555": true}); len(got) != 1 || got[0] != 0xA3B1 {
		t.Fatalf("proc ports = %v", got)
	}
	ns := `
  Proto  Local Address          Foreign Address        State           PID
  TCP    127.0.0.1:52001        0.0.0.0:0              LISTENING       4242
  TCP    [::1]:52002            [::]:0                 LISTENING       4242
  TCP    127.0.0.1:52003        127.0.0.1:443          ESTABLISHED     4242
`
	if got := parseNetstat(ns)[4242]; len(got) != 2 || got[0] != 52001 || got[1] != 52002 {
		t.Fatalf("netstat ports = %v", got)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for in, want := range map[string]bool{"1.1.11": true, "agy 1.2.3\n": true, "1.1.10": false, "0.9.99": false, "2.0.0": true} {
		if got, known := versionAtLeast(in, "1.1.11"); !known || got != want {
			t.Errorf("%q: got %v known %v", in, got, known)
		}
	}
	if _, known := versionAtLeast("dev", "1.1.11"); known {
		t.Error("dev should be unknown")
	}
}
