package ollama

// NewClientAt is a client for the server at base, without NewClient's check
// that it is the server containers reach, so tests can point it at an
// httptest server on a random port.
func NewClientAt(base string) *Client { return newClient(base) }

// Base is the URL c asks.
func (c *Client) Base() string { return c.base }
