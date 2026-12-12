package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	_ "unsafe" // go:linkname

	"github.com/caddyserver/caddy/v2/caddyconfig"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// A box's responses do not name the software that made them: Caddy's
// Server header is never sent, and the Via and Cache-Status entries
// Caddy and Souin add under their own names are taken out by
// quiet_headers (quietheaders.go), which the Caddyfile adapter here
// puts first in every server's routes. Neither has a hook in Caddy, so
// both reach an unexported variable of Caddy's by go:linkname. A
// linkname whose target is gone builds and links all the same, as a
// variable of its own (measured on Go 1.27.5), so each is checked
// against Caddy's exported view of it before it is used, and a Caddy
// that renames either stops this binary at its start, and every test of
// this package with it.

// serverHeader is the value Caddy's Server.ServeHTTP sets as the Server
// header of every response, before any route runs (caddyhttp's
// server.go). nil writes no header line, on HTTP/1, 2 or 3; an empty
// ServerHeader, which a build may set with -X, writes an empty one. A
// `header Server …` in the Caddyfile, or an upstream's Server through
// reverse_proxy, replaces it as before.
//
//go:linkname serverHeader github.com/caddyserver/caddy/v2/modules/caddyhttp.serverHeader
var serverHeader []string

// configAdapters is caddyconfig's registry of config adapters, which
// GetAdapter reads for the CLI, the admin API's /load and caddytest
// alike; RegisterAdapter refuses a name twice.
//
//go:linkname configAdapters github.com/caddyserver/caddy/v2/caddyconfig.configAdapters
var configAdapters map[string]caddyconfig.Adapter

func init() {
	if !slices.Equal(serverHeader, []string{caddyhttp.ServerHeader}) {
		panic(fmt.Sprintf("moteld: caddyhttp.serverHeader is %q, not [%q]: the linkname no longer reaches Caddy's Server header (quiet.go)", serverHeader, caddyhttp.ServerHeader))
	}
	serverHeader = nil

	adapter := configAdapters["caddyfile"]
	if adapter == nil {
		panic("moteld: no caddyfile adapter in caddyconfig.configAdapters: the linkname no longer reaches Caddy's adapters (quiet.go)")
	}
	configAdapters["caddyfile"] = quietAdapter{adapter}
}

// quietAdapter is the Caddyfile adapter with quiet_headers first in the
// adapted config's servers (quietRoutes).
type quietAdapter struct {
	caddyconfig.Adapter
}

func (a quietAdapter) Adapt(body []byte, options map[string]any) ([]byte, []caddyconfig.Warning, error) {
	out, warnings, err := a.Adapter.Adapt(body, options)
	if err != nil {
		return out, warnings, err
	}
	quieted, err := quietRoutes(out)
	if err != nil {
		return nil, warnings, fmt.Errorf("putting quiet_headers in the adapted config: %w", err)
	}
	return quieted, warnings, nil
}

// quietRoute is the route quietRoutes puts first: no matcher, not
// terminal, so every request passes it on to the routes after it.
var quietRoute = []byte(`{"handle":[{"handler":"quiet_headers"}]}`)

// quietRoutes puts quietRoute first in each list of routes of the http
// app's servers, their `routes` and their `errors.routes`. A list that
// is empty or absent is left so: a server with no routes adds nothing
// to a response but Server, and error routes, once there are any, run
// for every error, which Caddy otherwise answers with its status alone.
// One that already starts with it gets no second. The route goes in as
// text at the lists' openings, so nothing else in the config moves or
// changes: decoded into Caddy's types and encoded again, it would come
// back as those types write JSON, which is not always as they read it
// (caddytls.PublicKeyAlgorithm reads a name and writes a number).
func quietRoutes(cfg []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(cfg))
	var at []int64
	routes := func() error {
		off, err := routeListOpening(dec)
		if off > 0 {
			at = append(at, off)
		}
		return err
	}
	err := jsonObject(dec, func(key string) error {
		if key != "apps" {
			return skipValue(dec)
		}
		return jsonObject(dec, func(key string) error {
			if key != "http" {
				return skipValue(dec)
			}
			return jsonObject(dec, func(key string) error {
				if key != "servers" {
					return skipValue(dec)
				}
				return jsonObject(dec, func(string) error {
					return jsonObject(dec, func(key string) error {
						switch key {
						case "routes":
							return routes()
						case "errors":
							return jsonObject(dec, func(key string) error {
								if key != "routes" {
									return skipValue(dec)
								}
								return routes()
							})
						}
						return skipValue(dec)
					})
				})
			})
		})
	})
	if err != nil {
		return nil, err
	}
	if len(at) == 0 {
		return cfg, nil
	}
	out := make([]byte, 0, len(cfg)+len(at)*(len(quietRoute)+1))
	prev := int64(0)
	for _, off := range at {
		out = append(out, cfg[prev:off]...)
		out = append(out, quietRoute...)
		out = append(out, ',')
		prev = off
	}
	return append(out, cfg[prev:]...), nil
}

var errShape = errors.New("the adapted config is not shaped as Caddy's JSON")

// jsonObject reads the object (or null) the decoder is at, handing each key
// to field, which must read or skip its value.
func jsonObject(dec *json.Decoder, field func(key string) error) error {
	t, err := dec.Token()
	if err != nil || t == nil {
		return err
	}
	if t != json.Delim('{') {
		return errShape
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if err := field(t.(string)); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func skipValue(dec *json.Decoder) error {
	var v json.RawMessage
	return dec.Decode(&v)
}

// routeListOpening reads the route list (or null) the decoder is at,
// and returns the offset just inside its opening bracket; 0 for a list
// to leave as it is.
func routeListOpening(dec *json.Decoder) (int64, error) {
	t, err := dec.Token()
	if err != nil || t == nil {
		return 0, err
	}
	if t != json.Delim('[') {
		return 0, errShape
	}
	off := dec.InputOffset()
	if !dec.More() {
		_, err := dec.Token()
		return 0, err
	}
	var first json.RawMessage
	if err := dec.Decode(&first); err != nil {
		return 0, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, first); err != nil {
		return 0, err
	}
	if bytes.Equal(compact.Bytes(), quietRoute) {
		off = 0
	}
	for dec.More() {
		if err := skipValue(dec); err != nil {
			return 0, err
		}
	}
	_, err = dec.Token()
	return off, err
}
