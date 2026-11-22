package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/giulianoo0/ss/internal/clientip"
	"github.com/giulianoo0/ss/internal/config"
)

const (
	hsts = "max-age=31536000; includeSubDomains"
	// tvShellAncestors are who may frame /tv: the Samsung app's local shell,
	// a packaged widget served from file: (app: on older Tizen).
	tvShellAncestors = "frame-ancestors 'self' file: app:"
	cspReportPath    = "/api/csp-report"
	maxCSPReport     = 8 << 10
	cspReportsPerIP  = 30
)

// contentPolicy is the page's Content-Security-Policy, sent as Report-Only
// while what it would block is learnt from the reports. Fetches and media go
// to hosts only known at run time (the bucket's domains, each room's relay,
// an extension's CDN, the desktop app's IPC, jlocal), so connect-src and
// media-src stay broad; what it locks down is where scripts, frames and
// plugins come from. The hash is index.html's onload that turns the Lato
// stylesheet on; 'unsafe-eval' is the matroska-subtitles bundle's fallback.
func contentPolicy(cfg config.Config) string {
	extensions := ""
	if cfg.ExtensionBase != "" {
		scheme := cfg.ExtensionScheme
		if scheme == "" {
			scheme = "https"
		}
		extensions = " " + scheme + "://*." + cfg.ExtensionBase
	}
	return strings.Join([]string{
		"default-src 'self'",
		"script-src 'self' 'unsafe-eval' 'wasm-unsafe-eval' 'unsafe-hashes' 'sha256-MhtPZXr7+LpJUY5qtMutB+qWfQtMaPccfe7QXtCcEYc=' https://challenges.cloudflare.com",
		"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com",
		"font-src 'self' data: blob: https://fonts.gstatic.com",
		"img-src 'self' data: blob: https:",
		"media-src 'self' data: blob: https:",
		"connect-src 'self' https: wss: ipc: http://ipc.localhost http://127.0.0.1:40392 ws://127.0.0.1:40392",
		"worker-src 'self' blob:",
		"frame-src 'self' https://challenges.cloudflare.com" + extensions,
		"manifest-src 'self'",
		"object-src 'none'",
		"base-uri 'self'",
		"form-action 'self' https://discord.com",
		"report-uri " + cspReportPath,
	}, "; ")
}

// isTVPage is the page the Samsung shell frames.
func isTVPage(path string) bool {
	return path == "/tv" || path == "/tv/"
}

func privacyHeaders(cfg config.Config) gin.HandlerFunc {
	secure := strings.HasPrefix(cfg.PublicOrigin, "https://")
	policy := contentPolicy(cfg)
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("X-Content-Type-Options", "nosniff")
		if secure {
			c.Header("Strict-Transport-Security", hsts)
		}
		// Report-Only cannot carry frame-ancestors, so the framing rule is
		// enforced on its own.
		if isTVPage(path) {
			c.Header("Content-Security-Policy", tvShellAncestors)
		} else {
			c.Header("X-Frame-Options", "DENY")
			c.Header("Content-Security-Policy", "frame-ancestors 'none'")
		}
		// The TV build is the legacy bundle for old TV browsers, with its own
		// inline loader; the policy is for the site.
		if !isTVPage(path) && !strings.HasPrefix(path, "/tv-app/") {
			c.Header("Content-Security-Policy-Report-Only", policy)
		}
		if strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/ws/") {
			c.Header("Cache-Control", "no-store")
		}
		c.Next()
	}
}

// cspReport logs what the Report-Only policy would have blocked, a few per
// address, so the policy can be tightened and then enforced.
func cspReport(behindEdge bool) gin.HandlerFunc {
	limiter := newWindowLimiter(cspReportsPerIP, time.Hour)
	return func(c *gin.Context) {
		defer c.Status(http.StatusNoContent)
		if !limiter.allow(clientip.Subscriber(requestIP(c.Request, behindEdge))) {
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxCSPReport))
		if err != nil {
			return
		}
		var report struct {
			Body struct {
				Document  string `json:"document-uri"`
				Directive string `json:"effective-directive"`
				Violated  string `json:"violated-directive"`
				Blocked   string `json:"blocked-uri"`
				Source    string `json:"source-file"`
			} `json:"csp-report"`
		}
		if json.Unmarshal(body, &report) != nil {
			return
		}
		r := report.Body
		directive := r.Directive
		if directive == "" {
			directive = r.Violated
		}
		slog.WarnContext(c.Request.Context(), "csp report", "directive", directive, "blocked", truncate(stripQuery(r.Blocked), 200),
			"document", truncate(stripQuery(r.Document), 200), "source", truncate(stripQuery(r.Source), 200))
	}
}

func stripQuery(raw string) string {
	raw, _, _ = strings.Cut(raw, "#")
	raw, _, _ = strings.Cut(raw, "?")
	return raw
}

func truncate(value string, n int) string {
	if len(value) <= n {
		return value
	}
	return value[:n]
}
