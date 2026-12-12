package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// sentWriter is the writer under quiet_headers: it keeps the headers
// each response it sends carries, as net/http does when it writes them:
// the map as it stands at a 1xx, at WriteHeader, or at a first Write,
// ReadFrom or Flush.
type sentWriter struct {
	h      http.Header
	sent   []sent
	final  bool
	body   strings.Builder
	readBy string // "ReadFrom" when the body came through it
}

type sent struct {
	status int
	header http.Header
}

func newSentWriter() *sentWriter { return &sentWriter{h: http.Header{}} }

func (w *sentWriter) Header() http.Header { return w.h }

func (w *sentWriter) WriteHeader(status int) {
	if w.final {
		return
	}
	w.sent = append(w.sent, sent{status, w.h.Clone()})
	w.final = status >= 200 || status == http.StatusSwitchingProtocols
}

func (w *sentWriter) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(b)
}

func (w *sentWriter) ReadFrom(r io.Reader) (int64, error) {
	w.WriteHeader(http.StatusOK)
	w.readBy = "ReadFrom"
	return io.Copy(&w.body, r)
}

func (w *sentWriter) Flush() { w.WriteHeader(http.StatusOK) }

var errHijacked = errors.New("hijacked")

func (w *sentWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errHijacked
}

// final is the header the response went out with.
func (w *sentWriter) finalHeader(t *testing.T) http.Header {
	t.Helper()
	if len(w.sent) == 0 || !w.final {
		t.Fatalf("no final response was sent: %+v", w.sent)
	}
	return w.sent[len(w.sent)-1].header
}

// softwareHeaders is what a handler inside quiet_headers leaves for it:
// reverse_proxy's Via and Souin's Cache-Status.
func softwareHeaders(h http.Header) {
	h["Via"] = []string{"1.1 Caddy"}
	h.Set("Cache-Status", "Souin; hit; ttl=59; key=GET-http-example.com-/; detail=OTTER")
}

// serveQuiet runs handler inside quiet_headers on w.
func serveQuiet(t *testing.T, w http.ResponseWriter, handler caddyhttp.HandlerFunc) error {
	t.Helper()
	return quietHeaders{}.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil), handler)
}

// TestQuietWriterCommits: on every path that sends the headers, the
// software's entries are gone, and what else the handler set is sent.
func TestQuietWriterCommits(t *testing.T) {
	for name, write := range map[string]func(w http.ResponseWriter){
		"WriteHeader": func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) },
		"Write":       func(w http.ResponseWriter) { _, _ = w.Write([]byte("body")) },
		"ReadFrom": func(w http.ResponseWriter) {
			_, _ = w.(io.ReaderFrom).ReadFrom(strings.NewReader("body"))
		},
		"io.Copy": func(w http.ResponseWriter) { _, _ = io.Copy(w, onlyReader("body")) },
		"Flush through a ResponseController": func(w http.ResponseWriter) {
			_ = http.NewResponseController(w).Flush()
		},
		"101 of an upgrade": func(w http.ResponseWriter) { w.WriteHeader(http.StatusSwitchingProtocols) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newSentWriter()
			err := serveQuiet(t, w, func(w http.ResponseWriter, _ *http.Request) error {
				softwareHeaders(w.Header())
				w.Header().Set("X-App", "kept")
				write(w)
				// Set after the headers went: not sent, and not this
				// handler's to take out.
				w.Header().Add("Via", "1.1 Caddy")
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			h := w.finalHeader(t)
			if len(w.sent) != 1 {
				t.Errorf("sent %d responses, want 1", len(w.sent))
			}
			if v, ok := h["Via"]; ok {
				t.Errorf("Via sent: %q", v)
			}
			if v, ok := h["Cache-Status"]; ok {
				t.Errorf("Cache-Status sent: %q", v)
			}
			if h.Get("X-App") != "kept" {
				t.Errorf("the handler's own header was not sent: %v", h)
			}
		})
	}
}

// onlyReader is a reader io.Copy hands to the writer's ReadFrom, as a
// file is: a strings.Reader would write itself out through Write.
func onlyReader(s string) io.Reader { return struct{ io.Reader }{strings.NewReader(s)} }

// TestQuietWriterReadFromKeepsTheFastPath: a body copied into the
// writer reaches the underlying writer's ReadFrom (sendfile, for
// file_server), after the headers are quieted.
func TestQuietWriterReadFromKeepsTheFastPath(t *testing.T) {
	w := newSentWriter()
	if err := serveQuiet(t, w, func(w http.ResponseWriter, _ *http.Request) error {
		softwareHeaders(w.Header())
		_, err := io.Copy(w, onlyReader("body"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if w.readBy != "ReadFrom" || w.body.String() != "body" {
		t.Errorf("body %q, read by %q: the copy did not reach the underlying ReadFrom", w.body.String(), w.readBy)
	}
	if h := w.finalHeader(t); h.Get("Via") != "" || h.Get("Cache-Status") != "" {
		t.Errorf("sent %v", h)
	}
}

// TestQuietWriterInterim: a 1xx is not the response. It goes out
// without the software's entries too, the handler's map keeps them for
// what reads it after (observe, at the final WriteHeader), and the
// final response is quieted again.
func TestQuietWriterInterim(t *testing.T) {
	w := newSentWriter()
	var afterInterim http.Header
	if err := serveQuiet(t, w, func(w http.ResponseWriter, _ *http.Request) error {
		softwareHeaders(w.Header())
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		afterInterim = w.Header().Clone()
		w.WriteHeader(http.StatusOK)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(w.sent) != 2 || w.sent[0].status != http.StatusEarlyHints || w.sent[1].status != http.StatusOK {
		t.Fatalf("sent %+v, want a 103 and a 200", w.sent)
	}
	for _, s := range w.sent {
		if s.header.Get("Via") != "" || s.header.Get("Cache-Status") != "" {
			t.Errorf("%d sent %v", s.status, s.header)
		}
		if s.header.Get("Link") == "" {
			t.Errorf("%d lost the handler's Link: %v", s.status, s.header)
		}
	}
	if afterInterim.Get("Via") != "1.1 Caddy" || !strings.HasPrefix(afterInterim.Get("Cache-Status"), "Souin;") {
		t.Errorf("after the 103 the handler's map lost its entries: %v", afterInterim)
	}
}

// TestQuietWriterUnwritten: a response nothing wrote by the return
// (an error the server answers, or net/http's empty 200) is written from
// the same map after, so it is quieted at the return.
func TestQuietWriterUnwritten(t *testing.T) {
	w := newSentWriter()
	failed := caddyhttp.Error(http.StatusBadGateway, errors.New("dial"))
	err := serveQuiet(t, w, func(w http.ResponseWriter, _ *http.Request) error {
		softwareHeaders(w.Header())
		w.Header().Set("X-App", "kept")
		return failed
	})
	if !errors.Is(err, failed.Err) {
		t.Fatalf("error %v, want the handler's", err)
	}
	if len(w.sent) != 0 {
		t.Fatalf("quiet_headers wrote a response itself: %+v", w.sent)
	}
	h := w.Header()
	if h.Get("Via") != "" || h.Get("Cache-Status") != "" || h.Get("X-App") != "kept" {
		t.Errorf("the map the error is answered from: %v", h)
	}
}

// TestQuietWriterUnwraps: http.ResponseController reaches the writer
// under it for what quiet_headers does not wrap (Hijack, for a
// WebSocket through reverse_proxy).
func TestQuietWriterUnwraps(t *testing.T) {
	w := newSentWriter()
	if err := serveQuiet(t, w, func(w http.ResponseWriter, _ *http.Request) error {
		_, _, err := http.NewResponseController(w).Hijack()
		if !errors.Is(err, errHijacked) {
			t.Errorf("Hijack: %v, want the underlying writer's", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestQuietFinal: a final response's headers also lose Souin's
// stored-response headers.
func TestQuietFinal(t *testing.T) {
	h := http.Header{
		"X-Souin-Stored-Ttl":    {"1m0s"},
		"X-Souin-Stored-Length": {"3"},
		"X-Souin-Stored-Expiry": {"2026-12-11T00:00:00Z"},
		"Via":                   {"1.1 Caddy"},
		"Content-Type":          {"text/plain"},
	}
	quietFinal(h)
	if want := (http.Header{"Content-Type": {"text/plain"}}); !reflect.DeepEqual(h, want) {
		t.Errorf("got  %q\nwant %q", h, want)
	}
	for _, name := range souinStored {
		if name != http.CanonicalHeaderKey(name) {
			t.Errorf("%s is not as http.Header holds it, %s", name, http.CanonicalHeaderKey(name))
		}
	}
}

// TestQuietValues: which values go and which stay.
func TestQuietValues(t *testing.T) {
	for name, c := range map[string]struct {
		in, want http.Header
	}{
		"reverse_proxy's Via over HTTP/1.1": {
			in:   http.Header{"Via": {"1.1 Caddy"}},
			want: http.Header{},
		},
		"reverse_proxy's Via over HTTP/2 and 1.0": {
			in:   http.Header{"Via": {"2.0 Caddy", "1.0 Caddy"}},
			want: http.Header{},
		},
		"reverse_proxy's Via with a protocol name": {
			in:   http.Header{"Via": {"SPDY/3.1 Caddy"}},
			want: http.Header{},
		},
		"an upstream's chain after Caddy's own": {
			in:   http.Header{"Via": {"1.1 Caddy", "1.1 upstream-proxy", "1.0 fred, 1.1 p.example.net"}},
			want: http.Header{"Via": {"1.1 upstream-proxy", "1.0 fred, 1.1 p.example.net"}},
		},
		"Via entries Caddy does not write": {
			in:   http.Header{"Via": {"1.1 Caddy (comment)", "1.1 caddy", "Caddy", "x.1 Caddy", "1.1  Caddy", "/1.1 Caddy", "a/b/1.1 Caddy", "1.1 Caddy, 1.1 other"}},
			want: http.Header{"Via": {"1.1 Caddy (comment)", "1.1 caddy", "Caddy", "x.1 Caddy", "1.1  Caddy", "/1.1 Caddy", "a/b/1.1 Caddy", "1.1 Caddy, 1.1 other"}},
		},
		"Souin's hit": {
			in:   http.Header{"Cache-Status": {"Souin; hit; ttl=59; key=GET-https-example.com-/a; detail=OTTER"}},
			want: http.Header{},
		},
		"Souin's miss with a comma in its key": {
			in:   http.Header{"Cache-Status": {"Souin; fwd=uri-miss; stored; key=GET-https-example.com-/a?tags=x,y; detail=OTTER"}},
			want: http.Header{},
		},
		"the bare name": {
			in:   http.Header{"Cache-Status": {"Souin"}},
			want: http.Header{},
		},
		"an app's own": {
			in:   http.Header{"Cache-Status": {"app; hit"}},
			want: http.Header{"Cache-Status": {"app; hit"}},
		},
		"a cache the operator named": {
			in:   http.Header{"Cache-Status": {"edge; fwd=uri-miss; stored; key=GET-https-example.com-/; detail=OTTER"}},
			want: http.Header{"Cache-Status": {"edge; fwd=uri-miss; stored; key=GET-https-example.com-/; detail=OTTER"}},
		},
		"Souin's name in a named cache's key, and in an app's": {
			in:   http.Header{"Cache-Status": {"edge; fwd=uri-miss; stored; key=GET-https-example.com-/x?tags=a,Souin; detail=OTTER", "app; key=/a,Souin;y"}},
			want: http.Header{"Cache-Status": {"edge; fwd=uri-miss; stored; key=GET-https-example.com-/x?tags=a,Souin; detail=OTTER", "app; key=/a,Souin;y"}},
		},
		"names that start with Souin's": {
			in:   http.Header{"Cache-Status": {"Souinx; hit", "Souin-edge; hit", "souin; hit"}},
			want: http.Header{"Cache-Status": {"Souinx; hit", "Souin-edge; hit", "souin; hit"}},
		},
		"Souin's name later in a value": {
			in:   http.Header{"Cache-Status": {"origin; hit, app; fwd=miss, Souin; hit; key=GET-https-h-/?a=1,2; detail=OTTER"}},
			want: http.Header{"Cache-Status": {"origin; hit, app; fwd=miss, Souin; hit; key=GET-https-h-/?a=1,2; detail=OTTER"}},
		},
		"a list with Souin's entry first": {
			in:   http.Header{"Cache-Status": {"Souin; hit, app; hit"}},
			want: http.Header{},
		},
		"Souin's name in an earlier entry's quoted string": {
			in:   http.Header{"Cache-Status": {`app; detail="a, Souin; b"`}},
			want: http.Header{"Cache-Status": {`app; detail="a, Souin; b"`}},
		},
		"Souin's name after a quoted string": {
			in:   http.Header{"Cache-Status": {`app; detail="a\", Souin", Souin; hit`}},
			want: http.Header{"Cache-Status": {`app; detail="a\", Souin", Souin; hit`}},
		},
		"values across lines": {
			in:   http.Header{"Cache-Status": {"app; hit", "Souin; fwd=bypass; detail=UNSUPPORTED-METHOD"}},
			want: http.Header{"Cache-Status": {"app; hit"}},
		},
		"the operator's Server and other headers": {
			in:   http.Header{"Server": {"x"}, "X-Powered-By": {"Caddy"}, "Via": {"1.1 Caddy"}},
			want: http.Header{"Server": {"x"}, "X-Powered-By": {"Caddy"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := c.in.Clone()
			was := quiet(h)
			if !reflect.DeepEqual(h, c.want) {
				t.Errorf("got  %q\nwant %q", h, c.want)
			}
			for k, v := range was {
				if !reflect.DeepEqual(v, c.in[k]) {
					t.Errorf("returned %s as %q, want it as it was, %q", k, v, c.in[k])
				}
			}
			for k := range c.in {
				if _, changed := was[k]; changed == reflect.DeepEqual(c.in[k], h[k]) {
					t.Errorf("%s: returned as changed %v, but it is %q, was %q", k, changed, h[k], c.in[k])
				}
			}
		})
	}
}
