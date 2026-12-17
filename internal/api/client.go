// Package api provides an HTTP client for the RepoSwarm API server.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/reposwarm/reposwarm-cli/internal/config"
	"github.com/reposwarm/reposwarm-cli/internal/output"
)

// Client talks to the RepoSwarm API server.
type Client struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

// New creates an API client.
func New(baseURL, token string) *Client {
	return &Client{
		BaseURL: baseURL,
		Token:   token,
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// apiResponse wraps all API responses.
type apiResponse struct {
	Data  json.RawMessage `json:"data"`
	Error string          `json:"error"`
}

// HTTPError is an API answer with status 400 or above. Body is the raw reply,
// so a caller can read fields beside "error" (a 409 names the running run).
type HTTPError struct {
	StatusCode int
	Body       []byte
	msg        string
}

// Error is the message for a terminal: API text has its control codes removed.
func (e *HTTPError) Error() string { return e.msg }

func newHTTPError(code int, path string, body []byte) *HTTPError {
	e := &HTTPError{StatusCode: code, Body: body}
	text := ""
	var apiErr apiResponse
	if json.Unmarshal(body, &apiErr) == nil && apiErr.Error != "" {
		text = safeText(apiErr.Error)
	}
	switch code {
	case 401:
		if text != "" {
			text += ": "
		}
		e.msg = "authentication failed (401): " + text + "run 'reposwarm config init' to update your token"
	case 404:
		e.msg = "not found (404): " + shownPath(path)
		// The API's own reason ("Prompt not found"), unless it only repeats the status.
		if text != "" && !strings.EqualFold(text, "not found") {
			e.msg = fmt.Sprintf("not found (404): %s (%s)", text, shownPath(path))
		}
	default:
		if text == "" {
			text = safeText(string(body))
		}
		e.msg = fmt.Sprintf("API error (%d): %s", code, text)
	}
	return e
}

// maxAPIText is how much API text an error line shows.
const maxAPIText = 300

// safeText is API text made safe to print: no control codes, no Unicode
// direction overrides, no URL userinfo secret, and at most maxAPIText
// bytes with a visible cut marker.
func safeText(s string) string {
	s = config.RedactURLsIn(strings.Map(func(r rune) rune {
		if (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, output.SafeText(s)))
	if len(s) <= maxAPIText {
		return s
	}
	cut := maxAPIText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return fmt.Sprintf("%s...(cut: %d bytes in all)", s[:cut], len(s))
}

// SafeText is text from outside (API answers, a typed word) made safe to
// echo in an error line; see safeText.
func SafeText(s string) string { return safeText(s) }

// shownPath is path as sent, or decoded and redacted when the decoded form
// holds a URL password (a name such as "https://u:pw@host/x" is sent with
// only its slashes encoded).
func shownPath(path string) string {
	if dec, err := url.PathUnescape(path); err == nil {
		if red := safeText(dec); red != output.SafeText(dec) {
			return red
		}
	}
	return output.SafeText(path)
}

// Get performs a GET request and unmarshals the response data.
func (c *Client) Get(ctx context.Context, path string, result any) error {
	return c.do(ctx, http.MethodGet, path, nil, result)
}

// Post performs a POST request and unmarshals the response data.
func (c *Client) Post(ctx context.Context, path string, body any, result any) error {
	return c.do(ctx, http.MethodPost, path, body, result)
}

// Put performs a PUT request and unmarshals the response data.
func (c *Client) Put(ctx context.Context, path string, body any, result any) error {
	return c.do(ctx, http.MethodPut, path, body, result)
}

// Patch performs a PATCH request and unmarshals the response data.
func (c *Client) Patch(ctx context.Context, path string, body any, result any) error {
	return c.do(ctx, http.MethodPatch, path, body, result)
}

// Delete performs a DELETE request and unmarshals the response data.
func (c *Client) Delete(ctx context.Context, path string, result any) error {
	return c.do(ctx, http.MethodDelete, path, nil, result)
}

func (c *Client) do(ctx context.Context, method, path string, body any, result any) error {
	if emptySegment(path) {
		// An empty name would hit another route ("/wiki/" is the list).
		return fmt.Errorf("%w: empty name in API path %s", ErrRefused, output.SafeText(path))
	}
	url := c.BaseURL + path

	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding request body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		// The parse error quotes the whole URL, password included; name
		// only the redacted base URL.
		return fmt.Errorf("creating request: invalid API URL %s (check apiUrl or --api-url)", config.RedactURL(c.BaseURL))
	}

	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("connection failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode >= 400 {
		return newHTTPError(resp.StatusCode, path, respBody)
	}

	if result == nil {
		return nil
	}

	// Try unwrapping { data: ... }
	var wrapped apiResponse
	if err := json.Unmarshal(respBody, &wrapped); err == nil && wrapped.Data != nil {
		return json.Unmarshal(wrapped.Data, result)
	}

	// Fall back to direct unmarshal
	return json.Unmarshal(respBody, result)
}

// Health checks the API connection.
func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	var h HealthResponse
	if err := c.Get(ctx, "/health", &h); err != nil {
		return nil, err
	}
	return &h, nil
}
