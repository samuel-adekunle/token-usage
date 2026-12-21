package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/samuel-adekunle/token-usage/internal/pricing"
	"github.com/samuel-adekunle/token-usage/internal/server"
	"github.com/samuel-adekunle/token-usage/internal/store"
	"github.com/samuel-adekunle/token-usage/internal/summary"
	"github.com/samuel-adekunle/token-usage/internal/types"
)

const (
	defaultPort = 8787
	systemdUnit = "token-usage.service"
)

type pathsConfig struct {
	home           string
	agyDir         string
	opencodeDB     string
	pricingPath    string
	ledgerPath     string
	dbPath         string
	snapshotPath   string
	serverCacheDir string
	pidFile        string
	logFile        string
	systemdPath    string
}

func defaultPaths() pathsConfig {
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.Getenv("HOME")
	}
	stateDir := filepath.Join(home, ".local", "state", "token-usage")
	cacheDir := filepath.Join(home, ".cache", "token-usage-server")
	return pathsConfig{
		home:           home,
		agyDir:         filepath.Join(home, ".gemini", "antigravity-cli"),
		opencodeDB:     filepath.Join(home, ".local", "share", "opencode", "opencode.db"),
		pricingPath:    resolveDefaultPricingPath(),
		ledgerPath:     filepath.Join(home, ".local", "share", "token-usage", "pricing-ledger.json"),
		dbPath:         filepath.Join(stateDir, "telemetry.db"),
		snapshotPath:   filepath.Join(stateDir, "dashboard-data.json"),
		serverCacheDir: cacheDir,
		pidFile:        filepath.Join(cacheDir, "server.pid"),
		logFile:        filepath.Join(cacheDir, "server.log"),
		systemdPath:    filepath.Join(home, ".config", "systemd", "user", systemdUnit),
	}
}

func resolveDefaultPricingPath() string {
	candidates := []string{}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "..", "data", "pricing.json"),
			filepath.Join(exeDir, "data", "pricing.json"),
		)
	}
	candidates = append(candidates, filepath.Join("data", "pricing.json"))
	for _, c := range candidates {
		abs, err := filepath.Abs(c)
		if err != nil {
			continue
		}
		if _, err := os.Stat(abs); err == nil {
			return abs
		}
	}
	if abs, err := filepath.Abs(filepath.Join("data", "pricing.json")); err == nil {
		return abs
	}
	return "data/pricing.json"
}

type commonFlags struct {
	antigravityDir string
	opencodeDBPath string
	pricingPath    string
	ledgerPath     string
	dbPath         string
	snapshotPath   string
	publicDir      string
	checkUpstream  bool
	source         string
	jsonOut        bool
	dryRun         bool
	force          bool
	noRefresh      bool
	port           int
}

func expandHome(home, p string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

func absExpand(home, p string) (string, error) {
	return filepath.Abs(expandHome(home, p))
}

func parseArgs(args []string, dp pathsConfig) (commonFlags, error) {
	f := commonFlags{
		antigravityDir: dp.agyDir,
		opencodeDBPath: dp.opencodeDB,
		pricingPath:    dp.pricingPath,
		ledgerPath:     dp.ledgerPath,
		dbPath:         dp.dbPath,
		snapshotPath:   dp.snapshotPath,
		checkUpstream:  true,
		source:         types.SourceAll,
		port:           defaultPort,
	}
	noOpencode := false
	opencodeDBSet := dp.opencodeDB

	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag := arg
		inlineVal := ""
		hasInline := false
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq > 0 {
				flag = arg[:eq]
				inlineVal = arg[eq+1:]
				hasInline = true
			}
		}

		needVal := func() (string, error) {
			if hasInline {
				return inlineVal, nil
			}
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return "", fmt.Errorf("missing value for %s", flag)
			}
			i++
			return args[i], nil
		}

		switch flag {
		case "--antigravity-dir":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			f.antigravityDir, err = absExpand(dp.home, v)
			if err != nil {
				return f, err
			}
		case "--opencode-db":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			opencodeDBSet, err = absExpand(dp.home, v)
			if err != nil {
				return f, err
			}
		case "--no-opencode":
			noOpencode = true
		case "--pricing":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			f.pricingPath, err = absExpand(dp.home, v)
			if err != nil {
				return f, err
			}
		case "--pricing-ledger":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			f.ledgerPath, err = absExpand(dp.home, v)
			if err != nil {
				return f, err
			}
		case "--db", "--duckdb":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			f.dbPath, err = absExpand(dp.home, v)
			if err != nil {
				return f, err
			}
		case "--output":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			f.snapshotPath, err = absExpand(dp.home, v)
			if err != nil {
				return f, err
			}
		case "--public-dir":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			f.publicDir, err = absExpand(dp.home, v)
			if err != nil {
				return f, err
			}
		case "--no-price-check":
			f.checkUpstream = false
		case "--source":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			if v != types.SourceAll && v != types.SourceAntigravity && v != types.SourceOpenCode {
				return f, fmt.Errorf("invalid --source: %s", v)
			}
			f.source = v
		case "--json":
			f.jsonOut = true
		case "--dry-run":
			f.dryRun = true
		case "--force":
			f.force = true
		case "--no-refresh":
			f.noRefresh = true
		case "--port":
			v, err := needVal()
			if err != nil {
				return f, err
			}
			p, err := strconv.Atoi(v)
			if err != nil || p <= 0 || p > 65535 {
				return f, fmt.Errorf("invalid --port: %s", v)
			}
			f.port = p
		default:
			return f, fmt.Errorf("unknown flag: %s", arg)
		}
	}

	if noOpencode {
		f.opencodeDBPath = ""
	} else {
		f.opencodeDBPath = opencodeDBSet
	}
	return f, nil
}

func runRefresh(ctx context.Context, f commonFlags) (types.DashboardPayload, types.RefreshResult, error) {
	payload, err := store.CollectDashboardPayload(ctx, store.CollectTelemetryOptions{
		AntigravityDir: f.antigravityDir,
		OpenCodeDBPath: f.opencodeDBPath,
		PricingPath:    f.pricingPath,
		LedgerPath:     f.ledgerPath,
		DBPath:         f.dbPath,
		CheckUpstream:  f.checkUpstream,
	})
	if err != nil {
		return types.DashboardPayload{}, types.RefreshResult{}, err
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return types.DashboardPayload{}, types.RefreshResult{}, err
	}
	if err := pricing.WriteFileAtomic(f.snapshotPath, encoded); err != nil {
		return types.DashboardPayload{}, types.RefreshResult{}, err
	}
	res := types.RefreshResult{
		OK:             true,
		GeneratedAtUTC: payload.Meta.GeneratedAtUTC,
		Total:          payload.Summary.Total,
		NonCached:      payload.Summary.NonCached,
		Calls:          payload.Summary.Calls,
		CostUSD:        types.RoundTo(payload.Summary.CostUSD, 2),
	}
	return payload, res, nil
}

func printRefreshLine(outputPath string, payload types.DashboardPayload) {
	m := payload.Meta
	s := payload.Summary
	fmt.Printf(
		"Refreshed %s | sessions=%d (agy=%d, oc=%d) transcripts=%d oc_scanned=%d calls=%s bad_lines=%d total=%s non_cached=%s cost=%s\n",
		outputPath,
		m.ConversationsCount,
		m.AntigravityConversationsCount,
		m.OpenCodeSessionsCount,
		m.TranscriptFilesCount,
		m.OpenCodeSessionsScanned,
		types.FmtInt(s.Calls),
		m.BadLines,
		types.FmtInt(s.Total),
		types.FmtInt(s.NonCached),
		types.FmtUsd(s.CostUSD),
	)
}

func runSyncCmd(name string, args ...string) (int, string, string) {
	cmd := exec.Command(name, args...)
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}
	return code, strings.TrimSpace(outBuf.String()), strings.TrimSpace(errBuf.String())
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isTokenUsagePid(pid int) bool {
	if pid <= 0 {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	parts := strings.Split(string(raw), "\x00")
	hasServeFg := false
	hasTokenUsage := false
	for _, p := range parts {
		if p == "_serve-fg" {
			hasServeFg = true
		}
		if strings.Contains(p, "token-usage") &&
			(strings.HasSuffix(p, "token-usage") || strings.HasSuffix(p, "/src/cli.ts")) {
			hasTokenUsage = true
		}
	}
	return hasServeFg && hasTokenUsage
}

type pidState struct {
	PID    int    `json:"pid"`
	Port   int    `json:"port"`
	Output string `json:"output,omitempty"`
}

func readPidState(pidFile string) *pidState {
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return nil
	}
	var st pidState
	if err := json.Unmarshal(data, &st); err != nil || st.PID <= 0 || st.Port <= 0 {
		return nil
	}
	return &st
}

func stopLocalServer(pidFile string, quiet bool) bool {
	st := readPidState(pidFile)
	stopped := false
	if st != nil && isTokenUsagePid(st.PID) {
		if proc, err := os.FindProcess(st.PID); err == nil {
			_ = proc.Signal(syscall.SIGTERM)
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) && isTokenUsagePid(st.PID) {
				time.Sleep(100 * time.Millisecond)
			}
			if isTokenUsagePid(st.PID) {
				_ = proc.Kill()
			}
		}
		stopped = true
		if !quiet {
			fmt.Printf("Stopped local server PID %d\n", st.PID)
		}
	}
	_ = os.Remove(pidFile)
	return stopped
}

func probeHealth(port int, timeout time.Duration) bool {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func waitForHealth(port int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if probeHealth(port, 500*time.Millisecond) {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func systemdUnitInstalled(dp pathsConfig) bool {
	return fileExists(dp.systemdPath)
}

func systemdUnitActive() bool {
	code, _, _ := runSyncCmd("systemctl", "--user", "is-active", "--quiet", systemdUnit)
	return code == 0
}

func probeHealthPublicURL(port int, timeout time.Duration) string {
	client := &http.Client{Timeout: timeout}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var body struct {
		PublicURL string `json:"public_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return ""
	}
	return strings.TrimSpace(body.PublicURL)
}

func systemdEnvValue(key string) string {
	code, stdout, _ := runSyncCmd("systemctl", "--user", "show", "-p", "Environment", "--value", systemdUnit)
	if code != 0 || stdout == "" {
		return ""
	}
	prefix := key + "="
	for _, tok := range strings.Fields(stdout) {
		unq := strings.Trim(tok, `"`)
		if strings.HasPrefix(unq, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(unq, prefix))
		}
	}
	return ""
}

func resolvePublicURL(port int) string {
	if v := strings.TrimSpace(os.Getenv("TOKEN_USAGE_PUBLIC_URL")); v != "" {
		return v
	}
	if v := probeHealthPublicURL(port, 500*time.Millisecond); v != "" {
		return v
	}
	if port == defaultPort {
		if v := systemdEnvValue("TOKEN_USAGE_PUBLIC_URL"); v != "" {
			return v
		}
	}
	return ""
}

func isNonLoopbackPublicURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.Host == "" {
		return false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return false
	default:
		return host != ""
	}
}

func caddyActive() bool {
	code, _, _ := runSyncCmd("systemctl", "is-active", "--quiet", "caddy.service")
	return code == 0
}

func getTailscaleStatusText() string {
	_, stdout, stderr := runSyncCmd("tailscale", "serve", "status")
	if stdout != "" {
		return stdout
	}
	return stderr
}

func hasTailscaleServePort(tsStatus string, port int) bool {
	suffix := fmt.Sprintf(":%d", port)
	for _, line := range strings.Split(tsStatus, "\n") {
		trimmed := strings.TrimRight(line, " \t\r")
		if strings.HasSuffix(trimmed, suffix) || strings.Contains(line, suffix+" ") {
			return true
		}
	}
	return false
}

func getTailscaleIdentity() (fqdn, shortHost, ipv4 string) {
	code, stdout, _ := runSyncCmd("tailscale", "status", "--self", "--json")
	if code != 0 || stdout == "" {
		return "", "", ""
	}
	var data struct {
		Self struct {
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
	}
	if err := json.Unmarshal([]byte(stdout), &data); err != nil {
		return "", "", ""
	}
	fqdn = strings.TrimSuffix(data.Self.DNSName, ".")
	if fqdn != "" {
		shortHost = strings.SplitN(fqdn, ".", 2)[0]
	}
	for _, ip := range data.Self.TailscaleIPs {
		if !strings.Contains(ip, ":") {
			ipv4 = ip
			break
		}
	}
	if ipv4 == "" && len(data.Self.TailscaleIPs) > 0 {
		ipv4 = data.Self.TailscaleIPs[0]
	}
	return fqdn, shortHost, ipv4
}

func cmdServeStart(ctx context.Context, dp pathsConfig, f commonFlags) int {
	if !f.noRefresh || !fileExists(f.snapshotPath) {
		payload, _, err := runRefresh(ctx, f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		printRefreshLine(f.snapshotPath, payload)
	}

	if f.port == defaultPort && systemdUnitInstalled(dp) {
		stopLocalServer(dp.pidFile, true)
		code, stdout, stderr := runSyncCmd("systemctl", "--user", "start", systemdUnit)
		if code != 0 {
			msg := stderr
			if msg == "" {
				msg = stdout
			}
			fmt.Fprintf(os.Stderr, "Error: failed starting %s: %s\n", systemdUnit, msg)
			return 1
		}
		if !waitForHealth(f.port, 5*time.Second) {
			fmt.Fprintf(os.Stderr, "Error: timed out waiting for http://127.0.0.1:%d/health\n", f.port)
			return 1
		}
		fmt.Printf("Systemd unit: %s (active)\n", systemdUnit)
		fmt.Printf("Local bind:   http://127.0.0.1:%d/\n", f.port)
		if pubURL := resolvePublicURL(f.port); pubURL != "" && caddyActive() {
			fmt.Printf("Public URL:   %s\n", pubURL)
		}
		return 0
	}

	stopLocalServer(dp.pidFile, false)
	if err := os.MkdirAll(dp.serverCacheDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	childArgs := []string{
		"_serve-fg",
		"--port", strconv.Itoa(f.port),
		"--output", f.snapshotPath,
		"--db", f.dbPath,
		"--antigravity-dir", f.antigravityDir,
		"--pricing", f.pricingPath,
	}
	if f.publicDir != "" {
		childArgs = append(childArgs, "--public-dir", f.publicDir)
	}
	if f.opencodeDBPath == "" {
		childArgs = append(childArgs, "--no-opencode")
	} else {
		childArgs = append(childArgs, "--opencode-db", f.opencodeDBPath)
	}
	if f.ledgerPath != "" {
		childArgs = append(childArgs, "--pricing-ledger", f.ledgerPath)
	}
	if !f.checkUpstream {
		childArgs = append(childArgs, "--no-price-check")
	}

	logF, err := os.OpenFile(dp.logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	cmd := exec.Command(exe, childArgs...)
	cmd.Stdin = nil
	cmd.Stdout = logF
	cmd.Stderr = logF
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logF.Close()
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return 1
	}
	_ = logF.Close()
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()

	pidBytes, _ := json.Marshal(pidState{PID: pid, Port: f.port, Output: f.snapshotPath})
	_ = pricing.WriteFileAtomic(dp.pidFile, pidBytes)

	if !waitForHealth(f.port, 5*time.Second) {
		fmt.Fprintf(os.Stderr, "Error: timed out waiting for http://127.0.0.1:%d/health. Log: %s\n", f.port, dp.logFile)
		return 1
	}

	pubURL := resolvePublicURL(f.port)
	useCaddy := f.port == defaultPort && pubURL != "" && caddyActive()
	if !useCaddy {
		fmt.Printf(
			"Note: Tailscale Serve changes require interactive sudo. Expose manually with:\n  sudo tailscale serve --bg --yes --tcp=%d tcp://localhost:%d\n",
			f.port, f.port,
		)
	}
	fmt.Printf("Server PID: %d\n", pid)
	fmt.Printf("Local bind: http://127.0.0.1:%d/\n", f.port)
	if useCaddy {
		fmt.Printf("Public URL: %s\n", pubURL)
	} else {
		fqdn, shortHost, ipv4 := getTailscaleIdentity()
		if fqdn != "" {
			fmt.Printf("Tailnet URL (MagicDNS FQDN): http://%s:%d/\n", fqdn, f.port)
		}
		if shortHost != "" {
			fmt.Printf("Tailnet URL (Short):         http://%s:%d/\n", shortHost, f.port)
		}
		if ipv4 != "" {
			fmt.Printf("Tailnet URL (IPv4):          http://%s:%d/\n", ipv4, f.port)
		}
	}
	fmt.Printf("Log file:   %s\n", dp.logFile)
	return 0
}

func cmdServeRestart(ctx context.Context, dp pathsConfig, f commonFlags) int {
	if f.port == defaultPort && systemdUnitInstalled(dp) {
		if !f.noRefresh {
			payload, _, err := runRefresh(ctx, f)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				return 1
			}
			printRefreshLine(f.snapshotPath, payload)
		}
		stopLocalServer(dp.pidFile, true)
		code, stdout, stderr := runSyncCmd("systemctl", "--user", "restart", systemdUnit)
		if code != 0 {
			msg := stderr
			if msg == "" {
				msg = stdout
			}
			fmt.Fprintf(os.Stderr, "Error: failed restarting %s: %s\n", systemdUnit, msg)
			return 1
		}
		if !waitForHealth(f.port, 5*time.Second) {
			fmt.Fprintf(os.Stderr, "Error: timed out waiting for http://127.0.0.1:%d/health\n", f.port)
			return 1
		}
		fmt.Printf("Systemd unit: %s (restarted)\n", systemdUnit)
		fmt.Printf("Local bind:   http://127.0.0.1:%d/\n", f.port)
		return 0
	}
	return cmdServeStart(ctx, dp, f)
}

func cmdServeStatus(dp pathsConfig, port int) int {
	if port == defaultPort && systemdUnitInstalled(dp) {
		unitActive := systemdUnitActive()
		health := probeHealth(port, 800*time.Millisecond)
		pubURL := resolvePublicURL(port)
		requireCaddy := isNonLoopbackPublicURL(pubURL)
		caddyOk := caddyActive()
		activeStr := "STOPPED"
		if unitActive {
			activeStr = "ACTIVE"
		}
		healthStr := "UNREACHABLE"
		if health {
			healthStr = fmt.Sprintf("OK (http://127.0.0.1:%d/health)", port)
		}
		caddyStr := "INACTIVE"
		if caddyOk {
			if pubURL != "" {
				caddyStr = fmt.Sprintf("ACTIVE (%s)", pubURL)
			} else {
				caddyStr = "ACTIVE"
			}
		}
		fmt.Printf("Systemd unit:  %s (%s)\n", systemdUnit, activeStr)
		fmt.Printf("Local health:  %s\n", healthStr)
		fmt.Printf("Caddy proxy:   %s\n", caddyStr)
		if pubURL != "" && caddyOk {
			fmt.Printf("Public URL:    %s\n", pubURL)
		}
		if unitActive && health && (!requireCaddy || caddyOk) {
			return 0
		}
		return 1
	}

	st := readPidState(dp.pidFile)
	effPort := port
	if st != nil {
		effPort = st.Port
	}
	pidAlive := st != nil && isTokenUsagePid(st.PID)
	health := probeHealth(effPort, 800*time.Millisecond)
	pubURL := resolvePublicURL(effPort)
	useCaddy := effPort == defaultPort && pubURL != "" && caddyActive()

	if pidAlive {
		fmt.Printf("Local process: RUNNING (PID %d)\n", st.PID)
	} else {
		fmt.Println("Local process: STOPPED")
	}
	if health {
		fmt.Printf("Local health:  OK (http://127.0.0.1:%d/health)\n", effPort)
	} else {
		fmt.Println("Local health:  UNREACHABLE")
	}
	if useCaddy {
		fmt.Printf("Caddy proxy:   ACTIVE (%s)\n", pubURL)
		fmt.Printf("Public URL:    %s\n", pubURL)
		if pidAlive && health {
			return 0
		}
		return 1
	}
	tsStatus := getTailscaleStatusText()
	portExposed := hasTailscaleServePort(tsStatus, effPort)
	if portExposed {
		fmt.Printf("Tailscale :%d: EXPOSED\n", effPort)
		fqdn, shortHost, ipv4 := getTailscaleIdentity()
		if fqdn != "" {
			fmt.Printf("Tailnet URL:   http://%s:%d/\n", fqdn, effPort)
		}
		if shortHost != "" {
			fmt.Printf("Short URL:     http://%s:%d/\n", shortHost, effPort)
		}
		if ipv4 != "" {
			fmt.Printf("IPv4 URL:      http://%s:%d/\n", ipv4, effPort)
		}
	} else {
		fmt.Printf("Tailscale :%d: NOT CONFIGURED\n", effPort)
	}
	if pidAlive && health {
		return 0
	}
	return 1
}

func cmdServeStop(dp pathsConfig, port int) int {
	if port == defaultPort && systemdUnitInstalled(dp) {
		stopLocalServer(dp.pidFile, true)
		code, stdout, stderr := runSyncCmd("systemctl", "--user", "stop", systemdUnit)
		if code != 0 {
			msg := stderr
			if msg == "" {
				msg = stdout
			}
			fmt.Fprintf(os.Stderr, "Warning: failed stopping %s: %s\n", systemdUnit, msg)
			return 1
		}
		fmt.Printf("Stopped %s.\n", systemdUnit)
		return 0
	}

	st := readPidState(dp.pidFile)
	effPort := port
	if st != nil {
		effPort = st.Port
	}
	if !stopLocalServer(dp.pidFile, false) {
		fmt.Println("No running local server found in PID file.")
	}
	tsStatus := getTailscaleStatusText()
	if hasTailscaleServePort(tsStatus, effPort) {
		fmt.Printf(
			"Note: Tailscale Serve changes require interactive sudo. Remove forwarder manually with:\n  sudo tailscale serve --tcp=%d tcp://localhost:%d off\n",
			effPort, effPort,
		)
	}
	fmt.Println("Remaining `tailscale serve status`:")
	if tsStatus != "" {
		fmt.Println(tsStatus)
	} else {
		fmt.Println("(none)")
	}
	return 0
}

func printUsage() {
	fmt.Println(strings.Join([]string{
		"Usage: token-usage <command> [options]",
		"",
		"Commands:",
		"  summary [--source all|antigravity|opencode] [--json] [--no-price-check]",
		"  refresh [--json] [--output PATH] [--db PATH] [--no-price-check]  (alias: dashboard)",
		"  sync-pricing [--dry-run] [--force] [--pricing PATH] [--pricing-ledger PATH]",
		"  serve start [--port 8787] [--no-refresh] [--no-price-check]",
		"  serve restart [--port 8787] [--no-refresh] [--no-price-check]",
		"  serve status [--port 8787]",
		"  serve stop [--port 8787]",
		"",
		"Deprecated aliases:",
		"  --duckdb PATH (alias for --db PATH)",
	}, "\n"))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printUsage()
		if len(args) == 0 {
			return 2
		}
		return 0
	}

	dp := defaultPaths()
	ctx := context.Background()
	cmd := args[0]

	switch cmd {
	case "sync-pricing":
		f, err := parseArgs(args[1:], dp)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		ledgerPath := f.ledgerPath
		if ledgerPath == "" {
			ledgerPath = dp.ledgerPath
		}
		res := pricing.SyncPricing(ctx, f.pricingPath, ledgerPath, pricing.SyncPricingOptions{
			DryRun: f.dryRun,
			Force:  f.force,
		})
		fmt.Println(res.Report)
		return res.ExitCode

	case "summary":
		f, err := parseArgs(args[1:], dp)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		payload, err := store.CollectDashboardPayload(ctx, store.CollectTelemetryOptions{
			AntigravityDir: f.antigravityDir,
			OpenCodeDBPath: f.opencodeDBPath,
			PricingPath:    f.pricingPath,
			LedgerPath:     f.ledgerPath,
			DBPath:         f.dbPath,
			CheckUpstream:  f.checkUpstream,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		if f.source == types.SourceAll {
			if f.jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				if err := enc.Encode(payload); err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					return 1
				}
			} else {
				fmt.Println(summary.FormatMarkdownSummary(payload.DashboardSlice))
			}
			return 0
		}
		view := payload.Sources[f.source]
		if f.jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(view); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				return 1
			}
		} else {
			fmt.Println(summary.FormatMarkdownSummary(view))
		}
		return 0

	case "refresh", "dashboard":
		f, err := parseArgs(args[1:], dp)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		payload, res, err := runRefresh(ctx, f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		if f.jsonOut {
			data, _ := json.Marshal(res)
			fmt.Println(string(data))
		} else {
			printRefreshLine(f.snapshotPath, payload)
		}
		return 0

	case "serve":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Error: unknown serve action: (missing)")
			return 1
		}
		action := args[1]
		f, err := parseArgs(args[2:], dp)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		switch action {
		case "start":
			return cmdServeStart(ctx, dp, f)
		case "restart":
			return cmdServeRestart(ctx, dp, f)
		case "status":
			return cmdServeStatus(dp, f.port)
		case "stop":
			return cmdServeStop(dp, f.port)
		default:
			fmt.Fprintf(os.Stderr, "Error: unknown serve action: %s\n", action)
			return 1
		}

	case "_serve-fg":
		f, err := parseArgs(args[1:], dp)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return 1
		}
		srv := server.NewHTTPServer(server.Config{
			Port:           f.port,
			Hostname:       "127.0.0.1",
			PublicDir:      f.publicDir,
			SnapshotPath:   f.snapshotPath,
			DBPath:         f.dbPath,
			AllowedOrigins: os.Getenv("TOKEN_USAGE_ALLOWED_ORIGINS"),
			FontCSSURL:     os.Getenv("TOKEN_USAGE_FONT_CSS"),
			PublicURL:      os.Getenv("TOKEN_USAGE_PUBLIC_URL"),
			OnRefresh: func(rctx context.Context) (types.DashboardPayload, types.RefreshResult, error) {
				return runRefresh(rctx, f)
			},
		})
		ln, err := net.Listen("tcp", srv.Addr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: failed binding %s: %v\n", srv.Addr, err)
			return 1
		}
		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
		errCh := make(chan error, 1)
		go func() {
			errCh <- srv.Serve(ln)
		}()
		select {
		case sig := <-sigCh:
			fmt.Fprintf(os.Stdout, "Received %s, shutting down...\n", sig)
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := srv.Shutdown(shutCtx); err != nil {
				fmt.Fprintf(os.Stderr, "Error during shutdown: %v\n", err)
				return 1
			}
			return 0
		case err := <-errCh:
			if err != nil && err != http.ErrServerClosed {
				fmt.Fprintf(os.Stderr, "Error: server failed: %v\n", err)
				return 1
			}
			return 0
		}

	default:
		printUsage()
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n", cmd)
		return 2
	}
}

func main() {
	os.Exit(run(os.Args[1:]))
}
