package main

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/caddytest"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// The tests in this file run Caddy in this test binary through
// caddytest, as souin_test.go's do, on its ports (admin :2999, http
// :9080, https :9443): a box's responses, from a Caddyfile through
// the adapter and the module graph moteld links, name neither Caddy
// nor Souin, and what the operator or an app sets is still sent.

func init() {
	caddy.RegisterModule(seenCacheStatus{})
	httpcaddyfile.RegisterHandlerDirective("test_seen_cache_status", func(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
		h.Next()
		return seenCacheStatus{}, nil
	})
}

// seenCacheStatus stands where observe stands in a route, and reads
// Cache-Status as observe does: when the headers are written, or at the
// return for a response nothing wrote. observe needs a liveswap app,
// which needs a systemd manager this lane does not have.
type seenCacheStatus struct{}

var (
	seenMu       sync.Mutex
	seenStatuses []string
)

func (seenCacheStatus) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.test_seen_cache_status",
		New: func() caddy.Module { return new(seenCacheStatus) },
	}
}

func (seenCacheStatus) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	sw := &seenWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}}
	err := next.ServeHTTP(sw, r)
	sw.note()
	return err
}

type seenWriter struct {
	*caddyhttp.ResponseWriterWrapper
	seen bool
}

func (w *seenWriter) note() {
	if !w.seen {
		w.seen = true
		seenMu.Lock()
		seenStatuses = append(seenStatuses, w.Header().Get("Cache-Status"))
		seenMu.Unlock()
	}
}

func (w *seenWriter) WriteHeader(status int) {
	if status >= 200 {
		w.note()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *seenWriter) Write(b []byte) (int, error) {
	w.note()
	return w.ResponseWriter.Write(b)
}

func takeSeen() []string {
	seenMu.Lock()
	defer seenMu.Unlock()
	s := seenStatuses
	seenStatuses = nil
	return s
}

// quietOrigin is the app behind the box: it sends a Via chain and a
// Cache-Status of its own on /proxied, a cacheable page under /cached/
// and /named/, and answers an upgrade on /ws with an echo.
type quietOrigin struct {
	*httptest.Server
	calls atomic.Int64
}

func startQuietOrigin(t *testing.T) *quietOrigin {
	t.Helper()
	o := &quietOrigin{}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.calls.Add(1)
		switch {
		case r.URL.Path == "/ws":
			if r.Header.Get("Upgrade") != "websocket" {
				http.Error(w, "no upgrade", http.StatusBadRequest)
				return
			}
			conn, brw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nServer: origin\r\n\r\n")
			_ = brw.Flush()
			line, _ := brw.ReadString('\n')
			_, _ = brw.WriteString("echo " + line)
			_ = brw.Flush()
			return
		case strings.HasPrefix(r.URL.Path, "/cached/"), strings.HasPrefix(r.URL.Path, "/named/"):
			w.Header().Set("Cache-Control", "public, max-age=60")
		default:
			w.Header()["Via"] = []string{"1.1 upstream-proxy"}
			w.Header().Set("Cache-Status", "app; hit")
			w.Header().Set("Server", "origin")
		}
		_, _ = fmt.Fprint(w, "from the origin")
	}))
	t.Cleanup(o.Close)
	return o
}

func (o *quietOrigin) hostPort() string { return strings.TrimPrefix(o.URL, "http://") }

// got is one response, its body read.
type got struct {
	status int
	proto  int
	header http.Header
	body   string
}

var (
	noRedirects = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	h1Client    = &http.Client{Timeout: 10 * time.Second, CheckRedirect: noRedirects}
	h2cClient   = &http.Client{Timeout: 10 * time.Second, CheckRedirect: noRedirects, Transport: &http.Transport{Protocols: h2c()}}
)

func h2c() *http.Protocols {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true)
	return &p
}

func fetch(t *testing.T, c *http.Client, method, url string, headers ...string) got {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i] == "Host" {
			req.Host = headers[i+1]
			continue
		}
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return got{status: res.StatusCode, proto: res.ProtoMajor, header: res.Header, body: string(body)}
}

// assertQuiet fails a response that names Caddy or Souin in any
// header, or carries a Server the test did not set.
func assertQuiet(t *testing.T, what string, g got, server string) {
	t.Helper()
	if v, ok := g.header["Server"]; ok && (server == "" || len(v) != 1 || v[0] != server) {
		t.Errorf("%s: Server %q, want %q", what, v, server)
	} else if !ok && server != "" {
		t.Errorf("%s: no Server, want %q", what, server)
	}
	for name, vs := range g.header {
		for _, v := range vs {
			l := strings.ToLower(name + ": " + v)
			if strings.Contains(l, "caddy") || strings.Contains(l, "souin") {
				t.Errorf("%s: %s: %s", what, name, v)
			}
		}
	}
}

func initQuiet(t *testing.T, config string) {
	t.Helper()
	caddytest.NewTester(t).InitServer(config, "caddyfile")
	if t.Failed() {
		t.FailNow()
	}
}

// TestQuietResponses: the responses a box gives, from a Caddyfile with
// no handle_errors, over HTTP/1.1 and HTTP/2.
func TestQuietResponses(t *testing.T) {
	origin := startQuietOrigin(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "static.txt"), []byte("static"), 0o644); err != nil {
		t.Fatal(err)
	}
	initQuiet(t, fmt.Sprintf(`
	{
		admin localhost:2999
		http_port 9080
		https_port 9443
		auto_https off
		servers {
			protocols h1 h2c
		}
		cache {
			otter
			ttl 60s
		}
	}
	http://localhost:9080 {
		root * %[1]s
		handle /static.txt {
			file_server
		}
		handle /missing.txt {
			file_server
		}
		handle /proxied {
			reverse_proxy %[2]s
		}
		handle /ws {
			reverse_proxy %[2]s
		}
		handle /dead {
			reverse_proxy 127.0.0.1:1
		}
		handle /cached/* {
			route {
				test_seen_cache_status
				cache
				reverse_proxy %[2]s
			}
		}
		handle /cached-dead/* {
			cache
			reverse_proxy 127.0.0.1:1
		}
		handle /named/* {
			route {
				cache {
					cache_name edge
				}
				reverse_proxy %[2]s
			}
		}
		handle /operator {
			header Server "x"
			respond "the operator's"
		}
	}`, root, origin.hostPort()))

	for _, c := range []struct {
		name   string
		client *http.Client
	}{{"HTTP/1.1", h1Client}, {"HTTP/2", h2cClient}} {
		t.Run(c.name, func(t *testing.T) {
			do := func(method, path string, headers ...string) got {
				t.Helper()
				g := fetch(t, c.client, method, "http://localhost:9080"+path, headers...)
				if c.client == h2cClient && g.proto != 2 {
					t.Fatalf("%s %s went over HTTP/%d", method, path, g.proto)
				}
				return g
			}
			if g := do("GET", "/static.txt"); g.status != 200 || g.body != "static" {
				t.Errorf("static: %d %q", g.status, g.body)
			} else {
				assertQuiet(t, "static 200", g, "")
			}
			if g := do("GET", "/missing.txt"); g.status != 404 {
				t.Errorf("missing: %d", g.status)
			} else {
				assertQuiet(t, "404 with no handle_errors", g, "")
			}
			if g := do("POST", "/static.txt"); g.status != 405 {
				t.Errorf("POST static: %d", g.status)
			} else {
				assertQuiet(t, "405", g, "")
			}
			if g := do("GET", "/dead"); g.status != 502 {
				t.Errorf("dead upstream: %d", g.status)
			} else {
				assertQuiet(t, "502", g, "")
			}
			if g := do("GET", "/cached-dead/a"); g.status != 502 {
				t.Errorf("cached dead upstream: %d", g.status)
			} else {
				assertQuiet(t, "502 through the cache", g, "")
			}
			if g := do("GET", "/", "Host", "unknown.example"); g.status != 200 || g.body != "" {
				t.Errorf("unmatched host: %d %q", g.status, g.body)
			} else {
				assertQuiet(t, "a host no site matches", g, "")
			}
			g := do("GET", "/proxied")
			assertQuiet(t, "proxied 200", g, "origin")
			if v := g.header.Values("Via"); len(v) != 1 || v[0] != "1.1 upstream-proxy" {
				t.Errorf("proxied: Via %q, want the upstream's alone", v)
			}
			if v := g.header.Values("Cache-Status"); len(v) != 1 || v[0] != "app; hit" {
				t.Errorf("proxied: Cache-Status %q, want the app's", v)
			}
			g = do("GET", "/operator")
			assertQuiet(t, "the operator's Server", g, "x")
		})
	}

	t.Run("cache", func(t *testing.T) {
		takeSeen()
		before := origin.calls.Load()
		for i, want := range []string{"Souin; fwd=uri-miss", "Souin; hit"} {
			g := fetch(t, h1Client, "GET", "http://localhost:9080/cached/a")
			if g.status != 200 || g.body != "from the origin" {
				t.Fatalf("cached %d: %d %q", i+1, g.status, g.body)
			}
			assertQuiet(t, fmt.Sprintf("cached %d", i+1), g, "")
			if v, ok := g.header["Cache-Status"]; ok {
				t.Errorf("cached %d: Cache-Status %q", i+1, v)
			}
			seen := takeSeen()
			if len(seen) != 1 || !strings.HasPrefix(seen[0], want) {
				t.Errorf("cached %d: the handler before the cache saw Cache-Status %q, want %q…", i+1, seen, want)
			}
		}
		if calls := origin.calls.Load() - before; calls != 1 {
			t.Errorf("the origin answered %d requests for a miss and a hit, want 1", calls)
		}
	})

	t.Run("a named cache", func(t *testing.T) {
		for i, want := range []string{"edge; fwd=uri-miss", "edge; hit"} {
			g := fetch(t, h1Client, "GET", "http://localhost:9080/named/a")
			assertQuiet(t, fmt.Sprintf("named %d", i+1), g, "")
			if v := g.header.Get("Cache-Status"); !strings.HasPrefix(v, want) {
				t.Errorf("named %d: Cache-Status %q, want %q…", i+1, v, want)
			}
		}
	})

	t.Run("websocket", func(t *testing.T) {
		req, err := http.NewRequest("GET", "http://localhost:9080/ws", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		// No client timeout: it would wrap the body, and the
		// connection the 101 hands over with it.
		res, err := (&http.Client{}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("upgrade: %d", res.StatusCode)
		}
		assertQuiet(t, "101", got{status: res.StatusCode, header: res.Header}, "origin")
		conn, ok := res.Body.(io.ReadWriteCloser)
		if !ok {
			t.Fatalf("the 101's body is %T, not the connection", res.Body)
		}
		if _, err := io.WriteString(conn, "ping\n"); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || line != "echo ping\n" {
			t.Errorf("through the upgraded connection: %q, %v", line, err)
		}
	})
}

// TestQuietErrorRoutes: a response from handle_errors, proxied or
// written, and a cache named in the global cache block.
func TestQuietErrorRoutes(t *testing.T) {
	origin := startQuietOrigin(t)
	initQuiet(t, fmt.Sprintf(`
	{
		admin localhost:2999
		http_port 9080
		https_port 9443
		auto_https off
		cache {
			otter
			ttl 60s
			cache_name edge
		}
	}
	http://localhost:9080 {
		handle /missing {
			error 404
		}
		handle /dead {
			reverse_proxy 127.0.0.1:1
		}
		handle /cached/* {
			cache
			reverse_proxy %[1]s
		}
		handle_errors 404 {
			rewrite * /proxied
			reverse_proxy %[1]s
		}
		handle_errors {
			respond "error {err.status_code}"
		}
	}`, origin.hostPort()))

	g := fetch(t, h1Client, "GET", "http://localhost:9080/missing")
	assertQuiet(t, "proxied from handle_errors", g, "origin")
	if v := g.header.Values("Via"); len(v) != 1 || v[0] != "1.1 upstream-proxy" {
		t.Errorf("handle_errors' proxy: Via %q, want the upstream's alone", v)
	}
	g = fetch(t, h1Client, "GET", "http://localhost:9080/dead")
	if g.status != 502 || g.body != "error 502" {
		t.Errorf("dead upstream: %d %q, want handle_errors' answer", g.status, g.body)
	}
	assertQuiet(t, "written by handle_errors", g, "")
	// Stored entries outlive a config load: a path of this test's own.
	for i, want := range []string{"edge; fwd=uri-miss", "edge; hit"} {
		g := fetch(t, h1Client, "GET", "http://localhost:9080/cached/b")
		assertQuiet(t, fmt.Sprintf("cached %d", i+1), g, "")
		if v := g.header.Get("Cache-Status"); !strings.HasPrefix(v, want) {
			t.Errorf("cached %d: Cache-Status %q, want %q… (cache_name in the global block)", i+1, v, want)
		}
	}
}

// TestQuietAutomaticHTTPS: the port 80 redirect, from the server Caddy
// makes for it, and an answer over TLS, HTTP/2.
func TestQuietAutomaticHTTPS(t *testing.T) {
	initQuiet(t, `
	{
		admin localhost:2999
		http_port 9080
		https_port 9443
		local_certs
		skip_install_trust
	}
	localhost {
		respond "over tls"
	}`)
	g := fetch(t, h1Client, "GET", "http://localhost:9080/")
	if g.status != http.StatusPermanentRedirect {
		t.Fatalf("http: %d, want the redirect", g.status)
	}
	assertQuiet(t, "the redirect", g, "")
	tlsClient := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, // the internal CA this test made
		ForceAttemptHTTP2: true,
	}}
	// The certificate is issued as the config starts, not before.
	var err error
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var res *http.Response
		if res, err = tlsClient.Get("https://localhost:9443/"); err == nil {
			_ = res.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("https: %v", err)
		}
	}
	g = fetch(t, tlsClient, "GET", "https://localhost:9443/")
	if g.status != 200 || g.body != "over tls" || g.proto != 2 {
		t.Fatalf("https: %d %q over HTTP/%d", g.status, g.body, g.proto)
	}
	assertQuiet(t, "over TLS", g, "")
}
