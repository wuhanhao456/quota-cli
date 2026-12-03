package provider

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Google Antigravity (反重力) does not publish a usage API. Like CodexBar, quota-cli reads it from
// what is already signed in on this machine, in this order:
//
//  1. The language server of a running Antigravity app or IDE. It listens on 127.0.0.1 and answers
//     RetrieveUserQuotaSummary / GetUserStatus when given the CSRF token from its command line.
//  2. The `agy` CLI's non-interactive usage report: `agy -p /usage --output-format json`
//     (agy 1.1.11 or later). This works on a headless server where only `agy` is signed in.
//
// ANTIGRAVITY_SOURCE=local or =cli limits the provider to one of these.

const antigravityTimeout = 100 * time.Second

const (
	agServicePrefix  = "/exa.language_server_pb.LanguageServerService/"
	agQuotaSummary   = agServicePrefix + "RetrieveUserQuotaSummary"
	agUserStatus     = agServicePrefix + "GetUserStatus"
	agMinAgyVersion  = "1.1.11"
	agPrintTimeout   = 90 * time.Second
	agVersionTimeout = 10 * time.Second
)

// agServer is one running Antigravity language server.
type agServer struct {
	pid       int
	csrf      string
	ports     []int
	extPort   int
	extCSRF   string
	isCLI     bool
	isIDEOnly bool
}

// Test seams.
var (
	findAntigravityServers = discoverAntigravityServers
	runAgyUsage            = runAgyUsageReport
)

func fetchAntigravity(ctx context.Context, _ *http.Client) (*Report, error) {
	mode := strings.ToLower(firstEnv("ANTIGRAVITY_SOURCE"))
	var errs []string

	if mode == "" || mode == "auto" || mode == "local" {
		servers := findAntigravityServers()
		for _, s := range servers {
			r, err := fetchAntigravityLocal(ctx, s)
			if err == nil {
				return r, nil
			}
			errs = append(errs, "local language server: "+err.Error())
		}
		if mode == "local" && len(servers) == 0 {
			return &Report{Source: "local"}, unconfigured("no running Antigravity app or IDE found (open Antigravity and sign in)")
		}
	}

	if mode == "" || mode == "auto" || mode == "cli" {
		bin := findAgy()
		if bin != "" {
			r, err := fetchAntigravityCLI(ctx, bin)
			if err == nil {
				return r, nil
			}
			errs = append(errs, "agy: "+err.Error())
		} else if mode == "cli" {
			return &Report{Source: "agy"}, unconfigured("agy not found (install the Antigravity CLI, run `agy` once to sign in, or set ANTIGRAVITY_CLI_PATH)")
		}
	}

	if len(errs) > 0 {
		return &Report{}, errors.New(strings.Join(errs, "; "))
	}
	return &Report{}, unconfigured("Antigravity is not running and the agy CLI was not found (open Antigravity, or install `agy` and sign in once; set ANTIGRAVITY_CLI_PATH if it is not on PATH)")
}

// ---- local language server ----------------------------------------------------------------

func fetchAntigravityLocal(ctx context.Context, s agServer) (*Report, error) {
	// The language server uses a self-signed certificate; it is only ever trusted on loopback.
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, Proxy: nil}
	c := &http.Client{Transport: tr, Timeout: 8 * time.Second}
	defer tr.CloseIdleConnections()

	type endpoint struct {
		base, csrf string
	}
	var eps []endpoint
	for _, p := range s.ports {
		eps = append(eps, endpoint{fmt.Sprintf("https://127.0.0.1:%d", p), s.csrf})
	}
	if s.extPort > 0 {
		tok := s.extCSRF
		if tok == "" {
			tok = s.csrf
		}
		eps = append(eps, endpoint{fmt.Sprintf("http://127.0.0.1:%d", s.extPort), tok})
	}
	if len(eps) == 0 {
		return nil, errors.New("no listening port found for the language server")
	}

	var lastErr error
	for _, ep := range eps {
		var summary map[string]any
		err := agPost(ctx, c, ep.base+agQuotaSummary, ep.csrf, map[string]any{"forceRefresh": true}, &summary)
		var status map[string]any
		statusErr := agPost(ctx, c, ep.base+agUserStatus, ep.csrf, agMetadata(), &status)
		if err == nil {
			if r, perr := antigravitySummaryReport(summary); perr == nil {
				r.Source = "local"
				if statusErr == nil {
					applyAntigravityIdentity(r, status)
				}
				return r, nil
			} else {
				lastErr = perr
			}
		} else {
			lastErr = err
		}
		if statusErr == nil {
			if r, perr := antigravityStatusReport(status); perr == nil {
				r.Source = "local"
				return r, nil
			} else {
				lastErr = perr
			}
		} else if lastErr == nil {
			lastErr = statusErr
		}
	}
	return nil, lastErr
}

func agMetadata() map[string]any {
	return map[string]any{"metadata": map[string]any{
		"ideName": "antigravity", "extensionName": "antigravity", "ideVersion": "unknown", "locale": "en",
	}}
}

func agPost(ctx context.Context, c *http.Client, url, csrf string, body, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if csrf != "" {
		req.Header.Set("X-Codeium-Csrf-Token", csrf)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return &httpError{Status: resp.StatusCode}
	}
	return json.Unmarshal(data, out)
}

var (
	agCSRFRe     = regexp.MustCompile(`--csrf_token[= ]+(\S+)`)
	agExtPortRe  = regexp.MustCompile(`--extension_server_port[= ]+(\d+)`)
	agExtCSRFRe  = regexp.MustCompile(`--extension_server_csrf_token[= ]+(\S+)`)
	agLangServer = regexp.MustCompile(`(?i)language[_-]server`)
)

// parseAntigravityCommand recognises an Antigravity language server command line.
func parseAntigravityCommand(pid int, cmd string) (agServer, bool) {
	lower := strings.ToLower(cmd)
	if !agLangServer.MatchString(executableName(cmd)) || !strings.Contains(lower, "antigravity") {
		return agServer{}, false
	}
	s := agServer{pid: pid}
	if m := agCSRFRe.FindStringSubmatch(cmd); m != nil {
		s.csrf = strings.Trim(m[1], `"'`)
	}
	if m := agExtPortRe.FindStringSubmatch(cmd); m != nil {
		s.extPort, _ = strconv.Atoi(m[1])
	}
	if m := agExtCSRFRe.FindStringSubmatch(cmd); m != nil {
		s.extCSRF = strings.Trim(m[1], `"'`)
	}
	s.isCLI = strings.Contains(lower, "antigravity-cli") || strings.Contains(lower, "antigravity_cli")
	s.isIDEOnly = strings.Contains(lower, "antigravity-ide")
	// Desktop servers refuse requests without the token, so a match without one is useless.
	if s.csrf == "" && !s.isCLI {
		return agServer{}, false
	}
	return s, true
}

// executableName returns the file name of the program in a command line, so that a shell or an
// editor that merely mentions a language server in its arguments is not mistaken for one.
func executableName(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	exe := cmd
	if strings.HasPrefix(cmd, `"`) {
		if end := strings.Index(cmd[1:], `"`); end >= 0 {
			exe = cmd[1 : end+1]
		}
	} else if i := strings.Index(cmd, " -"); i >= 0 {
		exe = cmd[:i]
	}
	if i := strings.LastIndexAny(exe, `/\`); i >= 0 {
		exe = exe[i+1:]
	}
	return exe
}

func discoverAntigravityServers() []agServer {
	var servers []agServer
	switch runtime.GOOS {
	case "linux":
		servers = linuxAntigravityServers()
	case "windows":
		servers = windowsAntigravityServers()
	default:
		servers = psAntigravityServers()
	}
	// The desktop app gives the richest summary, then the CLI, then the IDE extension.
	rank := func(s agServer) int {
		switch {
		case s.isIDEOnly:
			return 2
		case s.isCLI:
			return 1
		}
		return 0
	}
	sort.SliceStable(servers, func(i, j int) bool { return rank(servers[i]) < rank(servers[j]) })
	return servers
}

func linuxAntigravityServers() []agServer {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	uid := os.Getuid()
	var out []agServer
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join("/proc", e.Name())
		if owner, ok := fileUID(dir); ok && owner != uid {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		cmd := strings.TrimSpace(strings.ReplaceAll(string(raw), "\x00", " "))
		s, ok := parseAntigravityCommand(pid, cmd)
		if !ok {
			continue
		}
		s.ports = linuxListenPorts(dir)
		out = append(out, s)
	}
	return out
}

// linuxListenPorts maps a process's socket fds to listening TCP ports in its own net namespace.
func linuxListenPorts(procDir string) []int {
	fds, err := os.ReadDir(filepath.Join(procDir, "fd"))
	if err != nil {
		return nil
	}
	inodes := map[string]bool{}
	for _, fd := range fds {
		link, err := os.Readlink(filepath.Join(procDir, "fd", fd.Name()))
		if err == nil && strings.HasPrefix(link, "socket:[") {
			inodes[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
		}
	}
	var ports []int
	seen := map[int]bool{}
	for _, table := range []string{"tcp", "tcp6"} {
		b, err := os.ReadFile(filepath.Join(procDir, "net", table))
		if err != nil {
			continue
		}
		for _, p := range parseProcNetTCP(string(b), inodes) {
			if !seen[p] {
				seen[p] = true
				ports = append(ports, p)
			}
		}
	}
	sort.Ints(ports)
	return ports
}

func parseProcNetTCP(table string, inodes map[string]bool) []int {
	var ports []int
	for _, line := range strings.Split(table, "\n")[1:] {
		f := strings.Fields(line)
		if len(f) < 10 || f[3] != "0A" || !inodes[f[9]] { // 0A = LISTEN
			continue
		}
		i := strings.LastIndex(f[1], ":")
		if i < 0 {
			continue
		}
		if p, err := strconv.ParseInt(f[1][i+1:], 16, 32); err == nil {
			ports = append(ports, int(p))
		}
	}
	return ports
}

func windowsAntigravityServers() []agServer {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ps := `Get-CimInstance Win32_Process -Filter "Name like 'language%server%'" | Select-Object ProcessId,CommandLine | ConvertTo-Json -Compress`
	b, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", ps).Output()
	if err != nil {
		return nil
	}
	b = bytes.TrimSpace(b)
	var procs []struct {
		ProcessId   int
		CommandLine string
	}
	if bytes.HasPrefix(b, []byte("{")) {
		b = append(append([]byte("["), b...), ']')
	}
	if json.Unmarshal(b, &procs) != nil {
		return nil
	}
	var out []agServer
	for _, p := range procs {
		if s, ok := parseAntigravityCommand(p.ProcessId, p.CommandLine); ok {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	ns, err := exec.CommandContext(ctx, "netstat", "-ano", "-p", "TCP").Output()
	ns6, _ := exec.CommandContext(ctx, "netstat", "-ano", "-p", "TCPv6").Output()
	if err == nil {
		listen := parseNetstat(string(ns) + "\n" + string(ns6))
		for i := range out {
			out[i].ports = listen[out[i].pid]
		}
	}
	return out
}

// parseNetstat reads `netstat -ano` output into listening ports per PID.
func parseNetstat(s string) map[int][]int {
	out := map[int][]int{}
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || !strings.EqualFold(f[0], "TCP") || f[3] != "LISTENING" {
			continue
		}
		i := strings.LastIndex(f[1], ":")
		port, err1 := strconv.Atoi(f[1][i+1:])
		pid, err2 := strconv.Atoi(f[4])
		if i < 0 || err1 != nil || err2 != nil {
			continue
		}
		out[pid] = append(out[pid], port)
	}
	return out
}

// psAntigravityServers covers macOS and other Unix systems with ps and lsof.
func psAntigravityServers() []agServer {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ps", "-ax", "-o", "pid=,command=").Output()
	if err != nil {
		return nil
	}
	var out []agServer
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		sp := strings.IndexByte(line, ' ')
		if sp < 0 {
			continue
		}
		pid, err := strconv.Atoi(line[:sp])
		if err != nil {
			continue
		}
		s, ok := parseAntigravityCommand(pid, line[sp+1:])
		if !ok {
			continue
		}
		lsof, err := exec.CommandContext(ctx, "lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-a", "-p", strconv.Itoa(pid)).Output()
		if err == nil {
			for _, l := range strings.Split(string(lsof), "\n") {
				f := strings.Fields(l)
				if len(f) >= 9 {
					addr := f[8]
					if p, err := strconv.Atoi(addr[strings.LastIndex(addr, ":")+1:]); err == nil {
						s.ports = append(s.ports, p)
					}
				}
			}
		}
		out = append(out, s)
	}
	return out
}

// ---- agy CLI -------------------------------------------------------------------------------

func findAgy() string {
	if p, ok := os.LookupEnv("ANTIGRAVITY_CLI_PATH"); ok {
		// An explicit path is authoritative, even when it is wrong.
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			// agy runs in a temporary directory, so a relative path must be resolved now.
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
			return p
		}
		return ""
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p
	}
	var candidates []string
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			candidates = append(candidates,
				filepath.Join(d, "Programs", "Antigravity CLI", "agy.exe"),
				filepath.Join(d, "Programs", "agy", "agy.exe"),
				filepath.Join(d, "agy", "bin", "agy.exe"))
		}
		candidates = append(candidates, joinHome(".local", "bin", "agy.exe"))
	} else {
		candidates = append(candidates, joinHome(".local", "bin", "agy"), "/usr/local/bin/agy", "/opt/homebrew/bin/agy", "/usr/bin/agy")
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func fetchAntigravityCLI(ctx context.Context, bin string) (*Report, error) {
	raw, err := runAgyUsage(ctx, bin)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(extractJSON(raw), &doc); err != nil {
		return nil, fmt.Errorf("unexpected agy output: %w", err)
	}
	status, _ := doc["status"].(string)
	cmd, _ := doc["command"].(map[string]any)
	name, _ := cmd["name"].(string)
	if status != "SUCCESS" || name != "usage" {
		if status == "" {
			status = "unknown"
		}
		return nil, fmt.Errorf("agy usage report failed (status %s); run `agy` once to sign in", status)
	}
	data, _ := cmd["data"].(map[string]any)
	r, err := antigravitySummaryReport(data)
	if err != nil {
		return nil, err
	}
	r.Source = "agy"
	return r, nil
}

// extractJSON trims anything printed around the JSON object.
func extractJSON(b []byte) []byte {
	i, j := bytes.IndexByte(b, '{'), bytes.LastIndexByte(b, '}')
	if i < 0 || j < i {
		return b
	}
	return b[i : j+1]
}

var semverRe = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

func versionAtLeast(out, min string) (bool, bool) {
	m := semverRe.FindStringSubmatch(out)
	if m == nil {
		return false, false
	}
	n := semverRe.FindStringSubmatch(min)
	for i := 1; i <= 3; i++ {
		a, _ := strconv.Atoi(m[i])
		b, _ := strconv.Atoi(n[i])
		if a != b {
			return a > b, true
		}
	}
	return true, true
}

func agyEnv(dir string) []string {
	env := os.Environ()
	// "true" in lower case is required; agy ignores "1".
	env = append(env, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	if runtime.GOOS != "windows" && dir != "" {
		// A failed silent sign-in makes agy try to open a browser; give it launchers that fail
		// instead, so a quota check never pops up a login page.
		for _, name := range []string{"open", "xdg-open"} {
			_ = os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 1\n"), 0o700)
		}
		env = append(env, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "BROWSER="+filepath.Join(dir, "open"))
	}
	return env
}

func runAgyUsageReport(ctx context.Context, bin string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "quota-agy-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	env := agyEnv(dir)

	vctx, cancel := context.WithTimeout(ctx, agVersionTimeout)
	defer cancel()
	vcmd := exec.CommandContext(vctx, bin, "--version")
	vcmd.Env, vcmd.Dir = env, dir
	vout, err := vcmd.Output()
	if err != nil {
		return nil, fmt.Errorf("`agy --version` failed: %v", err)
	}
	// Before 1.1.11 print mode could treat /usage as a model prompt and spend quota.
	ok, known := versionAtLeast(string(vout), agMinAgyVersion)
	if !known || !ok {
		return nil, fmt.Errorf("agy %s or later is needed for usage reports (found %q)", agMinAgyVersion, strings.TrimSpace(string(vout)))
	}

	pctx, cancel2 := context.WithTimeout(ctx, agPrintTimeout)
	defer cancel2()
	cmd := exec.CommandContext(pctx, bin, "-p", "/usage", "--output-format", "json", "--print-timeout", "80s")
	cmd.Env, cmd.Dir = env, dir
	cmd.WaitDelay = 3 * time.Second
	var stdout bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, n: 1 << 20}
	if err := cmd.Run(); err != nil {
		if pctx.Err() != nil {
			return nil, errors.New("agy usage report timed out")
		}
		if stdout.Len() == 0 {
			// stderr is not echoed: it can contain account details.
			return nil, fmt.Errorf("agy usage report failed (%v); run `agy` once to sign in", err)
		}
	}
	return stdout.Bytes(), nil
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	q := p
	if len(q) > l.n {
		q = q[:l.n]
	}
	l.n -= len(q)
	_, err := l.w.Write(q)
	return len(p), err
}

// ---- parsing -------------------------------------------------------------------------------

// field returns the first present key, accepting camelCase and snake_case spellings.
func field(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func str(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// antigravitySummaryReport turns a quota summary (groups of buckets) into windows.
// It accepts the server response ({response:{groups}} or {groups}) and the agy report's data.
func antigravitySummaryReport(doc map[string]any) (*Report, error) {
	payload := doc
	for _, k := range []string{"response", "summary"} {
		if m, ok := doc[k].(map[string]any); ok {
			payload = m
			break
		}
	}
	groups, _ := payload["groups"].([]any)
	r := &Report{}
	for _, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			continue
		}
		family := agFamily(str(field(gm, "displayName", "display_name", "name")))
		buckets, _ := gm["buckets"].([]any)
		for _, b := range buckets {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			if d, _ := field(bm, "disabled").(bool); d {
				continue
			}
			id := str(field(bm, "bucketId", "bucket_id", "id"))
			frac, ok := num(field(bm, "remainingFraction", "remaining_fraction"))
			if !ok {
				if rem, isMap := field(bm, "remaining").(map[string]any); isMap {
					frac, ok = num(field(rem, "remainingFraction", "remaining_fraction"))
					if !ok && str(rem["case"]) == "remainingFraction" {
						frac, ok = num(rem["value"])
					}
				}
			}
			if id == "" || !ok {
				continue
			}
			cadence := agCadence(str(field(bm, "window")), id, str(field(bm, "displayName", "display_name", "name")))
			r.Windows = append(r.Windows, Window{
				ID:          strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(id)),
				Label:       strings.TrimSpace(family + " " + cadence),
				UsedPercent: clampPct((1 - frac) * 100),
				Unit:        "percent",
				ResetsAt:    timeOf(field(bm, "resetTime", "reset_time")),
			})
		}
	}
	if len(r.Windows) == 0 {
		return nil, errors.New("quota summary has no known quota")
	}
	// Keep Antigravity's family order, and within a family show the 5-hour meter first.
	fam := map[string]int{}
	for _, w := range r.Windows {
		if _, ok := fam[agFamilyOf(w.Label)]; !ok {
			fam[agFamilyOf(w.Label)] = len(fam)
		}
	}
	sort.SliceStable(r.Windows, func(i, j int) bool {
		fi, fj := fam[agFamilyOf(r.Windows[i].Label)], fam[agFamilyOf(r.Windows[j].Label)]
		if fi != fj {
			return fi < fj
		}
		return agCadenceRank(r.Windows[i].Label) < agCadenceRank(r.Windows[j].Label)
	})
	return r, nil
}

func agCadenceRank(label string) int {
	for i, suf := range agCadences {
		if strings.HasSuffix(label, " "+suf) || label == suf {
			return i
		}
	}
	return len(agCadences)
}

var agCadences = []string{"Session (5h)", "Daily", "Weekly", "Monthly"}

func agFamilyOf(label string) string {
	for _, suf := range agCadences {
		if strings.HasSuffix(label, " "+suf) {
			return strings.TrimSuffix(label, " "+suf)
		}
	}
	return label
}

// agFamily shortens Antigravity's group names ("Gemini Models", "Claude and GPT models").
func agFamily(name string) string {
	l := strings.ToLower(name)
	switch {
	case strings.Contains(l, "claude") && strings.Contains(l, "gpt"):
		return "Claude + GPT"
	case l == "gemini models" || l == "gemini":
		return "Gemini"
	}
	for _, suf := range []string{" models", " Models"} {
		name = strings.TrimSuffix(name, suf)
	}
	return name
}

func agCadence(window, id, name string) string {
	s := strings.ToLower(window + " " + id + " " + name)
	switch {
	case strings.Contains(s, "5h") || strings.Contains(s, "five") || strings.Contains(s, "session"):
		return "Session (5h)"
	case strings.Contains(s, "week"):
		return "Weekly"
	case strings.Contains(s, "day") || strings.Contains(s, "daily"):
		return "Daily"
	case strings.Contains(s, "month"):
		return "Monthly"
	}
	if name != "" {
		return name
	}
	return id
}

// antigravityStatusReport reads the older GetUserStatus payload, where each model carries a
// remaining fraction. Models share two pools, Gemini and Claude + GPT, so each pool shows its
// most constrained model.
func antigravityStatusReport(doc map[string]any) (*Report, error) {
	us, _ := doc["userStatus"].(map[string]any)
	if us == nil {
		return nil, errors.New("GetUserStatus returned no userStatus")
	}
	r := &Report{}
	applyAntigravityIdentity(r, doc)
	cfgData, _ := us["cascadeModelConfigData"].(map[string]any)
	cfgs, _ := cfgData["clientModelConfigs"].([]any)
	type pool struct {
		frac  float64
		reset *time.Time
	}
	pools := map[string]*pool{}
	order := []string{"Gemini", "Claude + GPT"}
	for _, c := range cfgs {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		label := str(cm["label"])
		model := ""
		if ma, ok := cm["modelOrAlias"].(map[string]any); ok {
			model = str(ma["model"])
		}
		l := strings.ToLower(label + " " + model)
		if strings.Contains(l, "lite") || strings.Contains(l, "image") || strings.Contains(l, "autocomplete") || strings.Contains(l, "tab ") {
			continue
		}
		var fam string
		switch {
		case strings.Contains(l, "gemini"):
			fam = "Gemini"
		case strings.Contains(l, "claude") || strings.Contains(l, "gpt"):
			fam = "Claude + GPT"
		default:
			continue
		}
		qi, _ := cm["quotaInfo"].(map[string]any)
		frac, ok := num(qi["remainingFraction"])
		if !ok {
			continue
		}
		p := pools[fam]
		if p == nil || frac < p.frac {
			pools[fam] = &pool{frac: frac, reset: timeOf(qi["resetTime"])}
		}
	}
	for _, fam := range order {
		p := pools[fam]
		if p == nil {
			continue
		}
		id := "gemini"
		if fam != "Gemini" {
			id = "claude_gpt"
		}
		r.Windows = append(r.Windows, Window{
			ID: id + "_5h", Label: fam + " Session (5h)", UsedPercent: clampPct((1 - p.frac) * 100), Unit: "percent", ResetsAt: p.reset,
		})
	}
	if len(r.Windows) == 0 {
		return nil, errors.New("GetUserStatus has no model quota")
	}
	return r, nil
}

func applyAntigravityIdentity(r *Report, doc map[string]any) {
	us, _ := doc["userStatus"].(map[string]any)
	if us == nil {
		return
	}
	if e := str(us["email"]); e != "" {
		r.Account = e
	}
	if ps, ok := us["planStatus"].(map[string]any); ok {
		if pi, ok := ps["planInfo"].(map[string]any); ok {
			for _, k := range []string{"planDisplayName", "displayName", "productName", "planName", "planShortName"} {
				if v := str(pi[k]); v != "" {
					r.Plan = v
					return
				}
			}
		}
	}
	if ut, ok := us["userTier"].(map[string]any); ok {
		if v := str(ut["name"]); v != "" {
			r.Plan = v
		}
	}
}
