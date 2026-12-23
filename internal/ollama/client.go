package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dklassen/isolate/internal/service"
)

// ErrUnreachable is a server isolate could not ask for its models.
var ErrUnreachable = errors.New("cannot list the Ollama server's models")

// ErrOtherServer is an OLLAMA_HOST naming another server than the one
// containers reach. Checking it would check a server the run does not use.
var ErrOtherServer = errors.New("OLLAMA_HOST names another Ollama server than the one containers reach")

// errConfig is a Config NewClient can't build a client from.
var errConfig = errors.New("invalid Ollama config")

// ServiceName is Ollama's name among host services.
const ServiceName service.Name = "ollama"

// maxPort is the highest TCP port.
const maxPort = 65535

// openAIPath is where Ollama serves its OpenAI-compatible API. Paths are
// Ollama's API, not configuration.
const openAIPath = "/v1"

// Config is how isolate reaches the host's Ollama server.
type Config struct {
	// Scheme is how isolate and containers speak to it.
	Scheme string
	// Port is where it listens: the port containers reach through the
	// host's alias.
	Port int
	// Host is the host-side dial address: a bare loopback IP or
	// "localhost", since containers reach this machine's Port.
	Host string
	// Timeout bounds each request, so a hung server fails the caller
	// instead of stalling it.
	Timeout time.Duration
}

// DefaultConfig is Ollama's own default: http on 11434, dialed on
// 127.0.0.1, 10s per request.
func DefaultConfig() Config {
	return Config{Scheme: "http", Port: 11434, Host: "127.0.0.1", Timeout: 10 * time.Second}
}

// validate refuses a config whose server isn't this machine's or can't be
// dialed.
func (cfg Config) validate() error {
	switch {
	case cfg.Scheme == "":
		return fmt.Errorf("%w: no scheme", errConfig)
	case cfg.Port < 1 || cfg.Port > maxPort:
		return fmt.Errorf("%w: port %d is outside 1..%d", errConfig, cfg.Port, maxPort)
	case cfg.Timeout <= 0:
		return fmt.Errorf("%w: timeout %s is not positive", errConfig, cfg.Timeout)
	case !namesThisMachine(cfg.Host):
		// A bare host only: anything carrying a scheme, port, brackets or
		// path is neither a loopback IP nor "localhost".
		return fmt.Errorf("%w: host %q is not a bare loopback IP or localhost; containers reach this machine's port %d, so isolate must dial this machine", errConfig, cfg.Host, cfg.Port)
	}
	return nil
}

// url is the server on host, by cfg's scheme and port, at path.
func (cfg Config) url(host, path string) string {
	return (&url.URL{Scheme: cfg.Scheme, Host: net.JoinHostPort(host, strconv.Itoa(cfg.Port)), Path: path}).String()
}

// namesThisMachine reports whether host, a bare host, is one of this
// machine's names: a loopback IP or localhost. The one definition both
// Config.Host and OLLAMA_HOST are checked against.
func namesThisMachine(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Client is the Ollama server its Config names, asked over
// Ollama's native API. Build one with NewClient.
type Client struct {
	cfg  Config
	base string
	http *http.Client
	// err, if set, refuses every request: OLLAMA_HOST names another server
	// than the one containers reach.
	err error
}

var _ service.Service = (*Client)(nil)

// NewClient validates cfg and returns a client of that server. Scheme
// must be set, Port in 1..65535, Timeout positive and Host a bare loopback
// IP or localhost. OLLAMA_HOST, read through getenv, must name the same
// server: cfg's scheme and port, on any of this machine's names (or a listen
// address such as 0.0.0.0). Otherwise every request fails with
// ErrOtherServer, since the run would use a server other than the one
// checked; only a run that asks Ollama is refused.
func NewClient(cfg Config, getenv func(string) string) (*Client, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	c := &Client{cfg: cfg, base: cfg.url(cfg.Host, ""), http: &http.Client{Timeout: cfg.Timeout}}
	if named, same := cfg.parseHost(getenv("OLLAMA_HOST")); !same {
		c.err = fmt.Errorf("%w: OLLAMA_HOST is %s, containers reach %s (port %d on this machine); unset OLLAMA_HOST or point it there",
			ErrOtherServer, named, c.base, cfg.Port)
	}
	return c, nil
}

// parseHost reads raw, an OLLAMA_HOST, as Ollama's own CLI does ("host",
// "host:port", "scheme://host[:port]"), with cfg's scheme and port as
// defaults. It returns the server raw names and whether that is cfg's: same
// scheme and port, on one of this machine's names. A listen address (empty,
// 0.0.0.0, ::) is where a server listens, so it means this machine.
func (cfg Config) parseHost(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	scheme := cfg.Scheme
	if s, rest, ok := strings.Cut(raw, "://"); ok {
		// URL schemes are case-insensitive (RFC 3986).
		scheme, raw = strings.ToLower(s), rest
	}
	raw = strings.TrimSuffix(raw, "/")
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		// No port: a bracketed IPv6 host ("[::1]") is bare once unbracketed.
		host, port = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]"), strconv.Itoa(cfg.Port)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = cfg.Host
	}
	named := (&url.URL{Scheme: scheme, Host: net.JoinHostPort(host, port)}).String()
	return named, scheme == cfg.Scheme && port == strconv.Itoa(cfg.Port) && namesThisMachine(host)
}

// Name is ServiceName: the client is the host's Ollama service.
func (c *Client) Name() service.Name { return ServiceName }

// Port is the config's port, where containers reach the server.
func (c *Client) Port() int { return c.cfg.Port }

// OpenAIURL is the server's OpenAI-compatible API as reached from host, e.g.
// the container's alias for the host.
func (c *Client) OpenAIURL(host string) string { return c.cfg.url(host, openAIPath) }

type tagsResponse struct {
	Models []struct {
		Name         string       `json:"name"`
		Digest       string       `json:"digest"`
		Capabilities []Capability `json:"capabilities"`
		Details      struct {
			ContextLength int `json:"context_length"`
		} `json:"details"`
	} `json:"models"`
}

type psResponse struct {
	Models []struct {
		Name          string `json:"name"`
		ContextLength int    `json:"context_length"`
	} `json:"models"`
}

type showResponse struct {
	ModelInfo map[string]json.RawMessage `json:"model_info"`
}

// Models lists the installed models. A model's context is what the server
// runs it with when it is loaded (/api/ps); otherwise its maximum, from
// /api/tags or, failing that, /api/show.
func (c *Client) Models(ctx context.Context) ([]Model, error) {
	var tags tagsResponse
	if err := c.call(ctx, http.MethodGet, "/api/tags", nil, &tags); err != nil {
		return nil, err
	}
	var ps psResponse
	if err := c.call(ctx, http.MethodGet, "/api/ps", nil, &ps); err != nil {
		return nil, err
	}
	running := make(map[string]int, len(ps.Models))
	for _, m := range ps.Models {
		running[m.Name] = m.ContextLength
	}
	models := make([]Model, 0, len(tags.Models))
	for _, t := range tags.Models {
		m := Model{Name: t.Name, Digest: t.Digest, Capabilities: t.Capabilities, ContextLength: running[t.Name]}
		if m.ContextLength == 0 {
			m.ContextLength = t.Details.ContextLength
		}
		if m.ContextLength == 0 {
			n, err := c.maxContext(ctx, t.Name)
			if err != nil {
				return nil, err
			}
			m.ContextLength = n
		}
		models = append(models, m)
	}
	return models, nil
}

// maxContext is the model's trained context from /api/show, whose
// model_info keys it by architecture ("<arch>.context_length"); 0 if absent.
func (c *Client) maxContext(ctx context.Context, name string) (int, error) {
	body, err := json.Marshal(map[string]string{"model": name})
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	var show showResponse
	if err := c.call(ctx, http.MethodPost, "/api/show", body, &show); err != nil {
		return 0, err
	}
	for k, v := range show.ModelInfo {
		if !strings.HasSuffix(k, ".context_length") {
			continue
		}
		var n int
		if err := json.Unmarshal(v, &n); err == nil {
			return n, nil
		}
	}
	return 0, nil
}

// call sends one API request and decodes its JSON reply into out. A client
// built for another server refuses it (ErrOtherServer). Every other
// failure, from dialing to decoding, is ErrUnreachable.
func (c *Client) call(ctx context.Context, method, path string, body []byte, out any) error {
	if c.err != nil {
		return c.err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w at %s: %w", ErrUnreachable, c.base, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w at %s: %w", ErrUnreachable, c.base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%w at %s: %s %s: %s", ErrUnreachable, c.base, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("%w at %s: %s: %w", ErrUnreachable, c.base, path, err)
	}
	return nil
}
