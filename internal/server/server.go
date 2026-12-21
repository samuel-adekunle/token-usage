package server

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samuel-adekunle/token-usage/internal/store"
	"github.com/samuel-adekunle/token-usage/internal/types"
)

//go:embed static/*
var embeddedStatic embed.FS

type Config struct {
	Port           int
	Hostname       string
	PublicDir      string
	SnapshotPath   string
	DBPath         string
	AllowedOrigins string
	FontCSSURL     string
	PublicURL      string
	OnRefresh      func(ctx context.Context) (types.DashboardPayload, types.RefreshResult, error)
	Quiet          bool
}

type staticSpec struct {
	file        string
	contentType string
}

var staticFiles = map[string]staticSpec{
	"/":           {file: "index.html", contentType: "text/html; charset=utf-8"},
	"/index.html": {file: "index.html", contentType: "text/html; charset=utf-8"},
	"/app.js":     {file: "app.js", contentType: "application/javascript; charset=utf-8"},
	"/styles.css": {file: "styles.css", contentType: "text/css; charset=utf-8"},
	"/icon.svg":   {file: "icon.svg", contentType: "image/svg+xml"},
}

type allowedOrigin struct {
	scheme string
	host   string
	port   string
}

var loopbackOriginHosts = map[string]bool{
	"127.0.0.1": true,
	"localhost": true,
	"::1":       true,
}

func normalizeOriginPort(scheme, port string) string {
	if port != "" {
		return port
	}
	if scheme == "https" {
		return "443"
	}
	if scheme == "http" {
		return "80"
	}
	return ""
}

func parseAllowedOrigins(raw string) []allowedOrigin {
	var out []allowedOrigin
	for _, entry := range strings.Split(raw, ",") {
		s := strings.TrimSpace(entry)
		if s == "" {
			continue
		}
		s = strings.TrimSuffix(s, "/")
		parsed, err := url.Parse(s)
		if err != nil || parsed.Opaque != "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			log.Printf("server: warning: ignoring malformed TOKEN_USAGE_ALLOWED_ORIGINS entry %q", entry)
			continue
		}
		scheme := strings.ToLower(parsed.Scheme)
		host := strings.ToLower(strings.Trim(parsed.Hostname(), "[]"))
		if scheme != "https" || host == "" {
			log.Printf("server: warning: ignoring TOKEN_USAGE_ALLOWED_ORIGINS entry %q (must be https://host[:port])", entry)
			continue
		}
		out = append(out, allowedOrigin{
			scheme: scheme,
			host:   host,
			port:   normalizeOriginPort(scheme, parsed.Port()),
		})
	}
	return out
}

func validateFontCSSURL(raw string) (fontURL, preconnectOrigin string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n\"'<>") {
		return "", "", false
	}
	for _, ch := range s {
		if ch < 0x21 || ch == 0x7f {
			return "", "", false
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return "", "", false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", "", false
	}
	return u.String(), "https://" + u.Host, true
}

func injectFontCSS(data []byte, fontURL, preconnectOrigin string) []byte {
	if fontURL == "" {
		return data
	}
	headIdx := bytes.Index(data, []byte("</head>"))
	if headIdx < 0 {
		return data
	}
	tags := fmt.Sprintf(
		"  <link rel=\"preconnect\" href=\"%s\" crossorigin>\n  <link href=\"%s\" rel=\"stylesheet\">\n</head>",
		html.EscapeString(preconnectOrigin),
		html.EscapeString(fontURL),
	)
	return bytes.Replace(data, []byte("</head>"), []byte(tags), 1)
}

func isAllowedOrigin(r *http.Request, extra []allowedOrigin) bool {
	secFetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if secFetchSite != "" && secFetchSite != "same-origin" && secFetchSite != "none" {
		return false
	}

	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Opaque != "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Host == "" {
			return false
		}
		scheme := strings.ToLower(parsed.Scheme)
		host := strings.ToLower(strings.Trim(parsed.Hostname(), "[]"))
		port := normalizeOriginPort(scheme, parsed.Port())
		for _, ao := range extra {
			if scheme == ao.scheme && host == ao.host && port == ao.port {
				return true
			}
		}
		if scheme != "http" && scheme != "https" {
			return false
		}
		if !loopbackOriginHosts[host] {
			return false
		}
	}
	return true
}

func IsAllowedRefreshOrigin(r *http.Request) bool {
	return isAllowedOrigin(r, nil)
}

type cachedSnapshot struct {
	raw     []byte
	sources map[string]json.RawMessage
	meta    store.WindowQueryMetadata
	mtimeNs int64
	size    int64
}

func parseSnapshot(raw []byte, mtimeNs, size int64) (*cachedSnapshot, error) {
	var envelope struct {
		Meta    types.DashboardMeta        `json:"meta"`
		Sources map[string]json.RawMessage `json:"sources"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	if envelope.Sources == nil {
		envelope.Sources = map[string]json.RawMessage{}
	}
	wMeta := store.WindowQueryMetadata{
		AllMeta: envelope.Meta,
	}
	if rawAgy, ok := envelope.Sources[types.SourceAntigravity]; ok {
		var srcEnv struct {
			Meta types.DashboardMeta `json:"meta"`
		}
		if err := json.Unmarshal(rawAgy, &srcEnv); err == nil {
			wMeta.AgyMeta = srcEnv.Meta
		}
	}
	if rawOc, ok := envelope.Sources[types.SourceOpenCode]; ok {
		var srcEnv struct {
			Meta types.DashboardMeta `json:"meta"`
		}
		if err := json.Unmarshal(rawOc, &srcEnv); err == nil {
			wMeta.OpenCodeMeta = srcEnv.Meta
		}
	}
	return &cachedSnapshot{
		raw:     raw,
		sources: envelope.Sources,
		meta:    wMeta,
		mtimeNs: mtimeNs,
		size:    size,
	}, nil
}

type Handler struct {
	cfg            Config
	allowedOrigins []allowedOrigin
	fontCSSURL     string
	fontOrigin     string
	publicURL      string
	mu             sync.RWMutex
	cache          *cachedSnapshot
	windowMu       sync.Mutex
	windowCache    map[string]*cachedSnapshot
	windowDBKey    string
	refreshMu      sync.Mutex
}

func NewHandler(cfg Config) *Handler {
	if cfg.Hostname == "" {
		cfg.Hostname = "127.0.0.1"
	}
	fontURL, fontOrigin, ok := validateFontCSSURL(cfg.FontCSSURL)
	if strings.TrimSpace(cfg.FontCSSURL) != "" && !ok {
		log.Printf("server: warning: ignoring invalid TOKEN_USAGE_FONT_CSS value %q (must be a clean https:// URL)", cfg.FontCSSURL)
	}
	h := &Handler{
		cfg:            cfg,
		allowedOrigins: parseAllowedOrigins(cfg.AllowedOrigins),
		fontCSSURL:     fontURL,
		fontOrigin:     fontOrigin,
		publicURL:      strings.TrimSpace(cfg.PublicURL),
		windowCache:    map[string]*cachedSnapshot{},
	}
	if info, err := os.Stat(cfg.SnapshotPath); err == nil {
		if raw, err := os.ReadFile(cfg.SnapshotPath); err == nil {
			if snap, err := parseSnapshot(raw, info.ModTime().UnixNano(), info.Size()); err == nil {
				h.cache = snap
			}
		}
	}
	return h
}

func NewHTTPServer(cfg Config) *http.Server {
	host := cfg.Hostname
	if host == "" {
		host = "127.0.0.1"
	}
	return &http.Server{
		Addr:              net.JoinHostPort(host, strconv.Itoa(cfg.Port)),
		Handler:           NewHandler(cfg),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      150 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

func (h *Handler) getLatestSnapshot() *cachedSnapshot {
	info, err := os.Stat(h.cfg.SnapshotPath)
	if err == nil {
		mtimeNs := info.ModTime().UnixNano()
		size := info.Size()
		h.mu.RLock()
		cur := h.cache
		h.mu.RUnlock()
		if cur != nil && cur.mtimeNs == mtimeNs && cur.size == size {
			return cur
		}
		if raw, err := os.ReadFile(h.cfg.SnapshotPath); err == nil {
			if snap, err := parseSnapshot(raw, mtimeNs, size); err == nil {
				h.mu.Lock()
				h.cache = snap
				h.mu.Unlock()
				return snap
			}
		}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.cache
}

func (h *Handler) getWindowSnapshot(ctx context.Context, window string) (*cachedSnapshot, int, error) {
	dbInfo, err := os.Stat(h.cfg.DBPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, http.StatusNotFound, errors.New("Dashboard telemetry database not generated yet")
		}
		return nil, http.StatusInternalServerError, err
	}

	allSnap := h.getLatestSnapshot()
	var snapMtimeNs, snapSize int64
	var meta store.WindowQueryMetadata
	if allSnap != nil {
		snapMtimeNs = allSnap.mtimeNs
		snapSize = allSnap.size
		meta = allSnap.meta
	}
	dbMtimeNs := dbInfo.ModTime().UnixNano()
	dbSize := dbInfo.Size()
	key := fmt.Sprintf("%d:%d|%d:%d", dbMtimeNs, dbSize, snapMtimeNs, snapSize)

	h.mu.RLock()
	if h.windowDBKey == key {
		if cached := h.windowCache[window]; cached != nil {
			h.mu.RUnlock()
			return cached, http.StatusOK, nil
		}
	}
	h.mu.RUnlock()

	h.windowMu.Lock()

	h.mu.RLock()
	if h.windowDBKey == key {
		if cached := h.windowCache[window]; cached != nil {
			h.mu.RUnlock()
			h.windowMu.Unlock()
			return cached, http.StatusOK, nil
		}
	}
	h.mu.RUnlock()

	payload, err := store.QueryDashboardPayloadFromDB(ctx, h.cfg.DBPath, window, meta)
	if err != nil {
		h.windowMu.Unlock()
		return nil, http.StatusInternalServerError, err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		h.windowMu.Unlock()
		return nil, http.StatusInternalServerError, err
	}
	snap, err := parseSnapshot(raw, dbMtimeNs, dbSize)
	if err != nil {
		h.windowMu.Unlock()
		return nil, http.StatusInternalServerError, err
	}

	h.mu.Lock()
	if h.windowDBKey != key {
		h.windowCache = map[string]*cachedSnapshot{}
		h.windowDBKey = key
	}
	h.windowCache[window] = snap
	h.mu.Unlock()
	h.windowMu.Unlock()
	debug.FreeOSMemory()
	return snap, http.StatusOK, nil
}

func (h *Handler) logRequest(r *http.Request, status int) {
	if h.cfg.Quiet {
		return
	}
	ts := types.FormatUTCISOSeconds(time.Now().UTC())
	target := r.URL.Path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	fmt.Fprintf(os.Stdout, "[%s] %s %s -> %d\n", ts, r.Method, target, status)
}

func writeBytes(w http.ResponseWriter, status int, contentType string, data []byte, headOnly bool) int {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if !headOnly && len(data) > 0 {
		_, _ = w.Write(data)
	}
	return status
}

func writeJSON(w http.ResponseWriter, status int, body any, headOnly bool) int {
	encoded, err := json.Marshal(body)
	if err != nil {
		encoded = []byte(`{"error":"Internal encoding error"}`)
		status = http.StatusInternalServerError
	}
	return writeBytes(w, status, "application/json; charset=utf-8", encoded, headOnly)
}

func splitRequestHost(rawHost string) (string, string, bool) {
	rawHost = strings.TrimSpace(rawHost)
	if rawHost == "" || strings.ContainsAny(rawHost, "@/?#\\ \t\r\n") {
		return "", "", false
	}
	if h, p, err := net.SplitHostPort(rawHost); err == nil {
		return strings.ToLower(strings.Trim(h, "[]")), p, h != ""
	}
	if strings.HasPrefix(rawHost, "[") && strings.HasSuffix(rawHost, "]") {
		inner := strings.Trim(rawHost, "[]")
		if net.ParseIP(inner) == nil {
			return "", "", false
		}
		return strings.ToLower(inner), "", true
	}
	return strings.ToLower(rawHost), "", true
}

func isAllowedHost(r *http.Request, extra []allowedOrigin) bool {
	host, port, ok := splitRequestHost(r.Host)
	if !ok {
		return false
	}
	if loopbackOriginHosts[host] {
		return true
	}
	for _, ao := range extra {
		if host != ao.host {
			continue
		}
		if port == "" || port == ao.port {
			return true
		}
	}
	return false
}

func setSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func writeMethodNotAllowed(w http.ResponseWriter, allow, msg string, headOnly bool) int {
	w.Header().Set("Allow", allow)
	return writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": msg}, headOnly)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	pathname := r.URL.Path
	method := strings.ToUpper(r.Method)
	isRead := method == http.MethodGet || method == http.MethodHead
	headOnly := method == http.MethodHead

	if !isAllowedHost(r, h.allowedOrigins) {
		status := writeJSON(w, http.StatusForbidden, map[string]string{"error": "Forbidden host header"}, headOnly)
		h.logRequest(r, status)
		return
	}

	var status int
	switch {
	case pathname == "/health":
		if !isRead {
			status = writeMethodNotAllowed(w, "GET, HEAD", "Method not allowed", headOnly)
		} else {
			var mtime any = nil
			if info, err := os.Stat(h.cfg.SnapshotPath); err == nil {
				mtime = float64(info.ModTime().UnixNano()) / 1e9
			} else if info, err := os.Stat(h.cfg.DBPath); err == nil {
				mtime = float64(info.ModTime().UnixNano()) / 1e9
			}
			resp := map[string]any{
				"status": "ok",
				"output": h.cfg.SnapshotPath,
				"db":     h.cfg.DBPath,
				"mtime":  mtime,
			}
			if h.publicURL != "" {
				resp["public_url"] = h.publicURL
			}
			status = writeJSON(w, http.StatusOK, resp, headOnly)
		}

	case pathname == "/api/data":
		if !isRead {
			status = writeMethodNotAllowed(w, "GET, HEAD", "Method not allowed", headOnly)
		} else {
			rawSource := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
			if rawSource == "" {
				rawSource = types.SourceAll
			}
			normWindow, _, windowOK := types.ParseWindowFilter(r.URL.Query().Get("window"))
			if rawSource != types.SourceAll && rawSource != types.SourceAntigravity && rawSource != types.SourceOpenCode {
				status = writeJSON(w, http.StatusBadRequest, map[string]string{
					"error": "Invalid source parameter; expected all, antigravity, or opencode",
				}, headOnly)
			} else if !windowOK {
				status = writeJSON(w, http.StatusBadRequest, map[string]string{
					"error": "Invalid window parameter; expected 7d, 30d, 90d, or all",
				}, headOnly)
			} else {
				var snap *cachedSnapshot
				if normWindow == types.WindowAll {
					snap = h.getLatestSnapshot()
					if snap == nil {
						status = writeJSON(w, http.StatusNotFound, map[string]string{
							"error": "Dashboard telemetry not generated yet",
						}, headOnly)
					}
				} else {
					var code int
					var wErr error
					snap, code, wErr = h.getWindowSnapshot(r.Context(), normWindow)
					if wErr != nil {
						status = writeJSON(w, code, map[string]string{
							"error": wErr.Error(),
						}, headOnly)
					}
				}
				if snap != nil {
					if rawSource == types.SourceAll {
						status = writeBytes(w, http.StatusOK, "application/json; charset=utf-8", snap.raw, headOnly)
					} else {
						sliceRaw, ok := snap.sources[rawSource]
						trimmed := bytes.TrimSpace(sliceRaw)
						if !ok || len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
							status = writeJSON(w, http.StatusNotFound, map[string]string{
								"error": "Telemetry source slice missing: " + rawSource,
							}, headOnly)
						} else {
							status = writeBytes(w, http.StatusOK, "application/json; charset=utf-8", sliceRaw, headOnly)
						}
					}
				}
			}
		}

	case pathname == "/api/refresh":
		if method != http.MethodPost {
			status = writeMethodNotAllowed(w, "POST", "Method not allowed; use POST", headOnly)
		} else if !isAllowedOrigin(r, h.allowedOrigins) {
			status = writeJSON(w, http.StatusForbidden, map[string]any{
				"ok":    false,
				"error": "Forbidden cross-origin refresh",
			}, false)
		} else if h.cfg.OnRefresh == nil {
			status = writeJSON(w, http.StatusInternalServerError, map[string]any{
				"ok":    false,
				"error": "Refresh handler not configured",
			}, false)
		} else {
			h.refreshMu.Lock()
			refreshCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			payload, summary, err := h.cfg.OnRefresh(refreshCtx)
			cancel()
			if err != nil {
				h.refreshMu.Unlock()
				status = writeJSON(w, http.StatusInternalServerError, map[string]any{
					"ok":    false,
					"error": err.Error(),
				}, false)
			} else {
				var nextSnap *cachedSnapshot
				raw, encErr := json.Marshal(payload)
				if encErr == nil {
					var mtimeNs, size int64
					if info, statErr := os.Stat(h.cfg.SnapshotPath); statErr == nil {
						mtimeNs = info.ModTime().UnixNano()
						size = info.Size()
					}
					if snap, parseErr := parseSnapshot(raw, mtimeNs, size); parseErr == nil {
						nextSnap = snap
					}
				}
				h.mu.Lock()
				if nextSnap != nil {
					h.cache = nextSnap
				}
				h.windowCache = map[string]*cachedSnapshot{}
				h.windowDBKey = ""
				h.mu.Unlock()
				h.refreshMu.Unlock()
				debug.FreeOSMemory()
				status = writeJSON(w, http.StatusOK, summary, false)
			}
		}

	default:
		if spec, ok := staticFiles[pathname]; ok {
			if !isRead {
				status = writeMethodNotAllowed(w, "GET, HEAD", "Method not allowed", headOnly)
			} else {
				var data []byte
				var err error
				if h.cfg.PublicDir != "" {
					data, err = os.ReadFile(filepath.Join(h.cfg.PublicDir, spec.file))
				} else {
					data, err = embeddedStatic.ReadFile(path.Join("static", spec.file))
				}
				if err != nil {
					status = writeJSON(w, http.StatusNotFound, map[string]string{
						"error": "Static asset not built: " + spec.file,
					}, headOnly)
				} else {
					if spec.file == "index.html" && h.fontCSSURL != "" {
						data = injectFontCSS(data, h.fontCSSURL, h.fontOrigin)
					}
					status = writeBytes(w, http.StatusOK, spec.contentType, data, headOnly)
				}
			}
		} else {
			status = writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"}, headOnly)
		}
	}

	h.logRequest(r, status)
}
