package httpapi

import (
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/giulianoo0/ss/internal/worker"
)

// relayPath is everything the data plane serves: bytes, hints, files and the
// probe, each behind a ticket. Nothing else of a worker is reachable here.
var relayPath = regexp.MustCompile(`^/v1/(f|hint|file|probe)/[A-Za-z0-9_.\-]+(/[0-9]+)?$`)

// relayRequestHeaders are the only ones a browser's request carries on:
// never the site's cookies or credentials.
var relayRequestHeaders = []string{
	"Range", "If-Range", "Content-Type", "Origin", "Accept",
	"Access-Control-Request-Method", "Access-Control-Request-Headers",
}

// relayResponseHeaders are the only ones a worker's answer carries back.
var relayResponseHeaders = []string{
	"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified",
	"Cache-Control", "Vary", "Retry-After", "Timing-Allow-Origin",
	"Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers",
	"Access-Control-Expose-Headers", "Access-Control-Max-Age",
}

// relayActiveTypes are what a browser would run or render as a document
// on the site's origin; a worker's answer never comes back as one.
var relayActiveTypes = map[string]bool{
	"text/html": true, "application/xhtml+xml": true, "image/svg+xml": true, "text/xml": true,
	"application/xml": true, "text/javascript": true, "application/javascript": true,
	"application/ecmascript": true, "text/ecmascript": true, "multipart/x-mixed-replace": true,
}

// RegisterRelayRoute streams /relay/{worker}/... to the worker's real base so
// browsers never learn its address. Authorization is the ticket in the path,
// which the destination worker verifies; the relay itself carries no
// credential of the site's and lets nothing active back onto its origin.
func RegisterRelayRoute(r gin.IRoutes, service *worker.Service) {
	if service == nil {
		return
	}
	transport := &http.Transport{
		DialContext:           service.RelayDial,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
	}
	r.Any("/relay/:workerID/*rest", func(c *gin.Context) {
		rest := c.Param("rest")
		if !relayPath.MatchString(rest) {
			c.JSON(http.StatusNotFound, gin.H{"error": "not_found"})
			return
		}
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		case http.MethodPost:
			if !strings.HasPrefix(rest, "/v1/hint/") {
				c.Status(http.StatusMethodNotAllowed)
				return
			}
		default:
			c.Status(http.StatusMethodNotAllowed)
			return
		}
		workerID := c.Param("workerID")
		base, ok := service.RelayTarget(workerID)
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "unknown_worker"})
			return
		}
		target, err := url.Parse(base)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "bad_worker_base"})
			return
		}
		proxy := &httputil.ReverseProxy{
			Transport: transport,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL = &url.URL{Scheme: target.Scheme, Host: target.Host, Path: rest, RawQuery: pr.In.URL.RawQuery}
				pr.Out.Host = target.Host
				pr.Out.Header = keepHeaders(pr.In.Header, relayRequestHeaders)
			},
			ModifyResponse: func(resp *http.Response) error {
				resp.Header = safeRelayResponseHeaders(resp.Header)
				return nil
			},
			FlushInterval: -1,
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				slog.Debug("relay proxy error", "worker", workerID, "error", err)
				w.WriteHeader(http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(c.Writer, c.Request)
	})
}

// redactRelayPath hides the ticket of a relayed data-plane path,
// /relay/{worker}/v1/{route}/{ticket}[/...], which is a bearer credential.
func redactRelayPath(path string) string {
	if !strings.HasPrefix(path, "/relay/") {
		return path
	}
	parts := strings.Split(path, "/")
	if len(parts) > 5 && parts[3] == "v1" {
		parts[5] = "[ticket]"
		return strings.Join(parts, "/")
	}
	if len(parts) > 3 {
		return strings.Join(parts[:3], "/") + "/[redacted]"
	}
	return path
}

func accessLogLine(param gin.LogFormatterParams) string {
	return fmt.Sprintf("[GIN] %v | %3d | %13v | %15s | %-7s %#v\n%s",
		param.TimeStamp.Format("2006/01/02 - 15:04:05"), param.StatusCode, param.Latency,
		param.ClientIP, param.Method, redactRelayPath(param.Path), param.ErrorMessage)
}

func keepHeaders(in http.Header, names []string) http.Header {
	out := http.Header{}
	for _, name := range names {
		if values := in.Values(name); len(values) > 0 {
			out[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
		}
	}
	return out
}

func safeRelayResponseHeaders(in http.Header) http.Header {
	out := keepHeaders(in, relayResponseHeaders)
	if kind := out.Get("Content-Type"); kind != "" {
		parsed, _, err := mime.ParseMediaType(kind)
		if err != nil || relayActiveTypes[strings.ToLower(parsed)] {
			out.Set("Content-Type", "application/octet-stream")
		}
	}
	out.Set("X-Content-Type-Options", "nosniff")
	out.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	return out
}
