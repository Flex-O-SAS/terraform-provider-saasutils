// Package confluenceapi is a minimal client for the Confluence Cloud REST API
// v2 pages endpoints (/wiki/api/v2). The v1 content endpoints have been
// removed by Atlassian.
package confluenceapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// ErrNotFound is returned when the requested object does not exist.
var ErrNotFound = errors.New("not found")

const maxRetries = 3

type Client struct {
	baseURL string
	user    string
	token   string
	http    *http.Client
}

// NewClient builds a client for a Confluence Cloud site. site is either a
// host name (example.atlassian.net) or a base URL (https://example.atlassian.net).
func NewClient(site, user, token string, timeout time.Duration) *Client {
	base := strings.TrimRight(site, "/")
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	return &Client{
		baseURL: base,
		user:    user,
		token:   token,
		http:    &http.Client{Timeout: timeout},
	}
}

// BaseURL returns the site base URL, without the /wiki suffix.
func (c *Client) BaseURL() string {
	return c.baseURL
}

type Body struct {
	Storage *Storage `json:"storage,omitempty"`
}

type Storage struct {
	Value          string `json:"value"`
	Representation string `json:"representation"`
}

type Version struct {
	Number  int    `json:"number"`
	Message string `json:"message,omitempty"`
}

type Page struct {
	ID         string   `json:"id"`
	Status     string   `json:"status"`
	Title      string   `json:"title"`
	SpaceID    string   `json:"spaceId"`
	ParentID   string   `json:"parentId"`
	ParentType string   `json:"parentType"`
	Version    *Version `json:"version"`
	Body       *Body    `json:"body"`
}

// StorageValue returns the page body in storage format, or "" when absent.
func (p *Page) StorageValue() string {
	if p.Body == nil || p.Body.Storage == nil {
		return ""
	}
	return p.Body.Storage.Value
}

// VersionNumber returns the page version, or 0 when absent.
func (p *Page) VersionNumber() int {
	if p.Version == nil {
		return 0
	}
	return p.Version.Number
}

// PageRequest is the payload of a page creation or update.
type PageRequest struct {
	ID       string   `json:"id,omitempty"`
	Status   string   `json:"status"`
	Title    string   `json:"title"`
	SpaceID  string   `json:"spaceId"`
	ParentID string   `json:"parentId,omitempty"`
	Body     *Storage `json:"body"`
	Version  *Version `json:"version,omitempty"`
}

type Space struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

type listResponse[T any] struct {
	Results []T `json:"results"`
}

// APIError carries the HTTP status and body of a failed call.
type APIError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("confluence API %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return err
		}
	}

	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
		if err != nil {
			return err
		}
		req.SetBasicAuth(c.user, c.token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		tflog.Debug(ctx, "Confluence HTTP request", map[string]any{"method": method, "path": path})
		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}

		if resp.StatusCode == http.StatusTooManyRequests && attempt < maxRetries {
			wait := time.Duration(attempt+1) * 2 * time.Second
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
				wait = time.Duration(s) * time.Second
			}
			tflog.Debug(ctx, "Confluence rate limit, retrying", map[string]any{"wait": wait.String()})
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			continue
		}

		if resp.StatusCode == http.StatusNotFound {
			return ErrNotFound
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return &APIError{Method: method, Path: path, Status: resp.StatusCode, Body: string(data)}
		}
		if out != nil && len(data) > 0 {
			return json.Unmarshal(data, out)
		}
		return nil
	}
}

// GetSpaceID resolves a space key into its numeric id.
func (c *Client) GetSpaceID(ctx context.Context, key string) (string, error) {
	var res listResponse[Space]
	if err := c.do(ctx, http.MethodGet, "/wiki/api/v2/spaces?keys="+url.QueryEscape(key), nil, &res); err != nil {
		return "", err
	}
	for _, s := range res.Results {
		if s.Key == key {
			return s.ID, nil
		}
	}
	return "", fmt.Errorf("space %q: %w", key, ErrNotFound)
}

// GetSpaceKey resolves a numeric space id into its key.
func (c *Client) GetSpaceKey(ctx context.Context, id string) (string, error) {
	var s Space
	if err := c.do(ctx, http.MethodGet, "/wiki/api/v2/spaces/"+url.PathEscape(id), nil, &s); err != nil {
		return "", err
	}
	return s.Key, nil
}

// GetPage returns a page with its body in storage format.
func (c *Client) GetPage(ctx context.Context, id string) (*Page, error) {
	var p Page
	if err := c.do(ctx, http.MethodGet, "/wiki/api/v2/pages/"+url.PathEscape(id)+"?body-format=storage", nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// FindPage returns the current page with this exact title in the space, or
// ErrNotFound. Titles are unique within a Confluence space.
func (c *Client) FindPage(ctx context.Context, spaceID, title string) (*Page, error) {
	q := url.Values{}
	q.Set("space-id", spaceID)
	q.Set("title", title)
	q.Set("status", "current")
	var res listResponse[Page]
	if err := c.do(ctx, http.MethodGet, "/wiki/api/v2/pages?"+q.Encode(), nil, &res); err != nil {
		return nil, err
	}
	for i := range res.Results {
		if res.Results[i].Title == title {
			return c.GetPage(ctx, res.Results[i].ID)
		}
	}
	return nil, ErrNotFound
}

// CreatePage creates a page.
func (c *Client) CreatePage(ctx context.Context, req PageRequest) (*Page, error) {
	var p Page
	if err := c.do(ctx, http.MethodPost, "/wiki/api/v2/pages", req, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// UpdatePage replaces a page. req.Version.Number must be the current version + 1.
func (c *Client) UpdatePage(ctx context.Context, id string, req PageRequest) (*Page, error) {
	req.ID = id // required in the body, not only in the path
	var p Page
	if err := c.do(ctx, http.MethodPut, "/wiki/api/v2/pages/"+url.PathEscape(id), req, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// DeletePage moves a page to the trash.
func (c *Client) DeletePage(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/wiki/api/v2/pages/"+url.PathEscape(id), nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// PageURL returns a browser URL of a page that does not depend on its title.
func (c *Client) PageURL(spaceKey, id string) string {
	return c.baseURL + "/wiki/spaces/" + url.PathEscape(spaceKey) + "/pages/" + url.PathEscape(id)
}
