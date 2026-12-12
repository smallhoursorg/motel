package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2/caddyconfig"
)

// TestServerHeaderUnset: the linkname reached Caddy's Server header
// (init checked its value against caddyhttp.ServerHeader before it
// cleared it), and nothing set it again.
func TestServerHeaderUnset(t *testing.T) {
	if serverHeader != nil {
		t.Fatalf("caddyhttp.serverHeader is %q, want nil", serverHeader)
	}
}

// TestCaddyfileAdapterIsQuiet: every caller that asks for the Caddyfile
// adapter by name gets the one that adds quiet_headers.
func TestCaddyfileAdapterIsQuiet(t *testing.T) {
	if _, ok := caddyconfig.GetAdapter("caddyfile").(quietAdapter); !ok {
		t.Fatalf("GetAdapter(\"caddyfile\") is %T, not quietAdapter", caddyconfig.GetAdapter("caddyfile"))
	}
}

// TestQuietRouteIsWhatReachWeighs: the route is, to the byte, the one
// box's reachability walk is tested with (box/reach_test.go,
// "quiet_headers first, as moteld adapts"): no matcher, not terminal,
// one handler. A change to it goes there too, or the box refuses every
// push.
func TestQuietRouteIsWhatReachWeighs(t *testing.T) {
	if got, want := string(quietRoute), `{"handle":[{"handler":"quiet_headers"}]}`; got != want {
		t.Fatalf("quietRoute is %s, box/reach_test.go weighs %s", got, want)
	}
}

// unquiet is the Caddyfile adapter as Caddy registers it.
func unquiet(t *testing.T) caddyconfig.Adapter {
	t.Helper()
	return caddyconfig.GetAdapter("caddyfile").(quietAdapter).Adapter
}

// withoutQuietRoutes is cfg with every route that is exactly quietRoute
// taken out, decoded; and how many there were, by list.
func withoutQuietRoutes(t *testing.T, cfg []byte) (any, map[string]int) {
	t.Helper()
	var v any
	if err := json.Unmarshal(cfg, &v); err != nil {
		t.Fatalf("%v\n%s", err, cfg)
	}
	var quietOne any
	if err := json.Unmarshal(quietRoute, &quietOne); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	servers, _ := dig(v, "apps", "http", "servers").(map[string]any)
	for name, s := range servers {
		srv := s.(map[string]any)
		for list, parent := range map[string]map[string]any{"routes": srv, "errors.routes": nil} {
			if list == "errors.routes" {
				parent, _ = srv["errors"].(map[string]any)
			}
			if parent == nil {
				continue
			}
			routes, _ := parent["routes"].([]any)
			var kept []any
			for _, r := range routes {
				if reflect.DeepEqual(r, quietOne) {
					counts[name+" "+list]++
					continue
				}
				kept = append(kept, r)
			}
			if routes != nil {
				parent["routes"] = kept
			}
		}
	}
	return v, counts
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// TestQuietAdapter: each server's routes, and its error routes where
// it has any, start with quiet_headers, once; nothing else in the
// adapted config changes, byte for byte outside the route put in.
func TestQuietAdapter(t *testing.T) {
	const in = `{
	http_port 9080
	https_port 9443
	servers :9443 {
		name main
	}
}
https://a.example.com:9443 {
	reverse_proxy localhost:1
	handle_errors {
		respond "{err.status_code}"
	}
}
https://b.example.com:9443 {
	respond "b"
}
:9081 {
	respond "plain"
}
`
	opts := map[string]any{"filename": "Caddyfile"}
	plain, plainWarnings, err := unquiet(t).Adapt([]byte(in), opts)
	if err != nil {
		t.Fatal(err)
	}
	got, warnings, err := caddyconfig.GetAdapter("caddyfile").Adapt([]byte(in), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(warnings, plainWarnings) {
		t.Errorf("warnings %v, want the adapter's %v", warnings, plainWarnings)
	}
	stripped, counts := withoutQuietRoutes(t, got)
	servers, _ := dig(stripped, "apps", "http", "servers").(map[string]any)
	if len(servers) != 2 {
		t.Fatalf("%d servers, want 2:\n%s", len(servers), got)
	}
	want := map[string]int{"main errors.routes": 1}
	for name := range servers {
		want[name+" routes"] = 1
	}
	if !reflect.DeepEqual(counts, want) {
		t.Errorf("quiet routes by list %v, want %v:\n%s", counts, want, got)
	}
	var plainV any
	if err := json.Unmarshal(plain, &plainV); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stripped, plainV) {
		t.Errorf("the config changed besides the routes put in:\n got %s\nwant %s", got, plain)
	}
	if back := bytes.ReplaceAll(got, append(append([]byte{}, quietRoute...), ','), nil); !bytes.Equal(back, plain) {
		t.Errorf("outside the routes put in, the bytes differ:\n got %s\nwant %s", back, plain)
	}
	for _, r := range []string{`"routes":[` + string(quietRoute) + `,`} {
		if n := strings.Count(string(got), r); n != 3 {
			t.Errorf("%d lists start with the route, want 3:\n%s", n, got)
		}
	}
}

// TestQuietAdapterShippedCaddyfiles: the Caddyfiles motel ships and
// tests with adapt as before but for the route put first, byte for byte.
func TestQuietAdapterShippedCaddyfiles(t *testing.T) {
	for _, file := range []string{
		"../../packaging/Caddyfile",
		"../../e2e/Caddyfile",
		"../../e2e/metrics/Caddyfile",
		"../../e2e/penaltybox/upstream.Caddyfile",
		"../../e2e/notify/Caddyfile",
		"../../e2e/backup/Caddyfile",
		"../../examples/box/deploy.example.com/Caddyfile",
	} {
		t.Run(file, func(t *testing.T) {
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			// e2e/Caddyfile imports the examples' snippets from where the
			// e2e image puts them.
			for _, ex := range []string{"deno", "node"} {
				abs, err := filepath.Abs("../../examples/" + ex + "/motel.caddy")
				if err != nil {
					t.Fatal(err)
				}
				body = bytes.ReplaceAll(body, []byte("/etc/motel/"+ex+"-example.caddy"), []byte(abs))
			}
			opts := map[string]any{"filename": file}
			plain, _, err := unquiet(t).Adapt(body, opts)
			if err != nil {
				t.Fatal(err)
			}
			got, _, err := caddyconfig.GetAdapter("caddyfile").Adapt(body, opts)
			if err != nil {
				t.Fatal(err)
			}
			if back := bytes.ReplaceAll(got, append(append([]byte{}, quietRoute...), ','), nil); !bytes.Equal(back, plain) {
				t.Errorf("outside the routes put in, the bytes differ:\n got %s\nwant %s", back, plain)
			}
			_, counts := withoutQuietRoutes(t, got)
			plainV, _ := withoutQuietRoutes(t, plain)
			servers, _ := dig(plainV, "apps", "http", "servers").(map[string]any)
			for name := range servers {
				if counts[name+" routes"] != 1 {
					t.Errorf("server %s: %d routes put in, want 1:\n%s", name, counts[name+" routes"], got)
				}
			}
		})
	}
}

// TestQuietAdapterPassesThrough: an adapter's error and its warnings
// come back as the adapter gave them; a config with no http app, or no
// routes, comes back as it was.
func TestQuietAdapterPassesThrough(t *testing.T) {
	failing := errors.New("adapting failed")
	for name, c := range map[string]struct {
		out        string
		adapterErr error
		want       string
		wantErr    error
	}{
		"an error":                 {out: "what it had", adapterErr: failing, want: "what it had", wantErr: failing},
		"no http app":              {out: `{"apps":{"tls":{"automation":{}}}}`, want: `{"apps":{"tls":{"automation":{}}}}`},
		"no apps":                  {out: `{"admin":{"listen":"localhost:2999"}}`, want: `{"admin":{"listen":"localhost:2999"}}`},
		"a server with no routes":  {out: `{"apps":{"http":{"servers":{"srv0":{"listen":[":80"]}}}}}`, want: `{"apps":{"http":{"servers":{"srv0":{"listen":[":80"]}}}}}`},
		"empty and null lists":     {out: `{"apps":{"http":{"servers":{"srv0":{"routes":[],"errors":{"routes":null}}}}}}`, want: `{"apps":{"http":{"servers":{"srv0":{"routes":[],"errors":{"routes":null}}}}}}`},
		"already put in":           {out: `{"apps":{"http":{"servers":{"srv0":{"routes":[{"handle":[{"handler":"quiet_headers"}]},{"handle":[{"handler":"x"}]}]}}}}}`, want: `{"apps":{"http":{"servers":{"srv0":{"routes":[{"handle":[{"handler":"quiet_headers"}]},{"handle":[{"handler":"x"}]}]}}}}}`},
		"already put in, indented": {out: "{\"apps\":{\"http\":{\"servers\":{\"srv0\":{\"routes\":[ {\"handle\": [ {\"handler\": \"quiet_headers\"} ] } ]}}}}}", want: "{\"apps\":{\"http\":{\"servers\":{\"srv0\":{\"routes\":[ {\"handle\": [ {\"handler\": \"quiet_headers\"} ] } ]}}}}}"},
		"indented, routes kept as written": {
			out:  "{\n \"apps\": {\"http\": {\"servers\": {\"s\": {\"routes\": [\n  {\"handle\": [{\"handler\": \"x\"}]}\n ], \"errors\": {\"routes\": [ {} ]}}}}}}",
			want: "{\n \"apps\": {\"http\": {\"servers\": {\"s\": {\"routes\": [" + string(quietRoute) + ",\n  {\"handle\": [{\"handler\": \"x\"}]}\n ], \"errors\": {\"routes\": [" + string(quietRoute) + ", {} ]}}}}}}",
		},
		"not Caddy's shape": {out: `{"apps":{"http":{"servers":{"srv0":{"routes":{}}}}}}`, wantErr: errShape},
	} {
		t.Run(name, func(t *testing.T) {
			warnings := []caddyconfig.Warning{{File: "Caddyfile", Line: 3, Message: "a warning"}}
			got, gotWarnings, err := quietAdapter{stubAdapter{out: []byte(c.out), warnings: warnings, err: c.adapterErr}}.Adapt([]byte("in"), nil)
			if !reflect.DeepEqual(gotWarnings, warnings) {
				t.Errorf("warnings %v, want %v", gotWarnings, warnings)
			}
			if !errors.Is(err, c.wantErr) || (c.wantErr == nil) != (err == nil) {
				t.Errorf("error %v, want %v", err, c.wantErr)
			}
			if (c.wantErr == nil || c.adapterErr != nil) && string(got) != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

type stubAdapter struct {
	out      []byte
	warnings []caddyconfig.Warning
	err      error
}

func (s stubAdapter) Adapt([]byte, map[string]any) ([]byte, []caddyconfig.Warning, error) {
	return s.out, s.warnings, s.err
}

// TestQuietAdapterTwice: the adapter's output, adapted for routes again,
// gains no second route.
func TestQuietAdapterTwice(t *testing.T) {
	once, _, err := caddyconfig.GetAdapter("caddyfile").Adapt([]byte("localhost:9080 {\n\trespond ok\n\thandle_errors {\n\t\trespond err\n\t}\n}\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := quietRoutes(once)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(once, twice) {
		t.Errorf("once %s\ntwice %s", once, twice)
	}
}
