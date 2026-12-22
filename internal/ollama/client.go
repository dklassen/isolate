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
)

// ErrUnreachable is a server isolate could not ask for its models.
var ErrUnreachable = errors.New("cannot list the Ollama server's models")

// ErrOtherServer is an OLLAMA_HOST naming another server than the one
// containers reach. Checking it would check a server the run does not use.
var ErrOtherServer = errors.New("OLLAMA_HOST names another Ollama server than the one containers reach")

// Port is the port containers reach Ollama on, through the host's alias; the
// ollama network mode allows only it.
const Port = 11434

// loopback is this host as the client dials it. Containers reach the host's
// Port through its alias, so the server on loopback:Port is theirs.
const loopback = "127.0.0.1"

// scheme is how containers and isolate speak to Ollama: plain HTTP.
const scheme = "http"

// DefaultTimeout bounds each request a host client makes, so a hung server
// fails the caller instead of stalling it.
const DefaultTimeout = 10 * time.Second

// Client is the Catalog of the Ollama server at its base URL, asked over
// Ollama's native API. Build one with NewClient.
type Client struct {
	base string
	http *http.Client
	// err, if set, refuses every request: the client was built for another
	// server than the one containers reach.
	err error
}

// NewClient is the Catalog of the server containers reach: Endpoint on this
// host's loopback address, with DefaultTimeout on each request. OLLAMA_HOST,
// read through getenv, may name that server in any local form (see BaseURL);
// naming another host, port or scheme makes every request fail with
// ErrOtherServer, since the run would use a server other than the one
// checked. Only a run that asks Ollama is refused.
func NewClient(getenv func(string) string) *Client {
	c := newClient(Endpoint(loopback))
	if named := BaseURL(getenv); !isLocal(named) {
		c.err = fmt.Errorf("%w: OLLAMA_HOST is %s, containers reach %s (port %d on this host); unset OLLAMA_HOST or point it there",
			ErrOtherServer, named, c.base, Port)
	}
	return c
}

func newClient(base string) *Client {
	return &Client{base: base, http: &http.Client{Timeout: DefaultTimeout}}
}

// isLocal reports whether base is this host's server on Port over plain
// HTTP, the server containers reach.
func isLocal(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != scheme || u.Port() != strconv.Itoa(Port) {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// Endpoint is the base URL of the Ollama server reached as host on Port, e.g.
// from inside a container through the host's alias.
func Endpoint(host string) string {
	return (&url.URL{Scheme: scheme, Host: net.JoinHostPort(host, strconv.Itoa(Port))}).String()
}

// BaseURL is the server Ollama's own CLI would talk to: OLLAMA_HOST, read
// through getenv, in any form Ollama accepts ("host", "host:port",
// "scheme://host[:port]"), else 127.0.0.1:11434. 0.0.0.0 is where a server
// listens, not an address to dial, so it means the local host.
func BaseURL(getenv func(string) string) string {
	raw := strings.TrimSpace(getenv("OLLAMA_HOST"))
	urlScheme := scheme
	if s, rest, ok := strings.Cut(raw, "://"); ok {
		urlScheme, raw = s, rest
	}
	raw = strings.TrimSuffix(raw, "/")
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		host, port = raw, strconv.Itoa(Port)
	}
	if host == "" || host == "0.0.0.0" {
		host = loopback
	}
	return (&url.URL{Scheme: urlScheme, Host: net.JoinHostPort(host, port)}).String()
}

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
