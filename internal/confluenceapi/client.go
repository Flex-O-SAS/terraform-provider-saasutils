// Package confluenceapi is a minimal client for the pages of the Confluence
// Cloud REST API v2.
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
	"strings"
	"time"
)

// ErrNotFound is returned for a page that does not exist or is in the trash.
var ErrNotFound = errors.New("not found")

type Client struct {
	baseURL string
	email   string
	token   string
	http    *http.Client
}

// Page is a published page. Body is in the Confluence storage format.
type Page struct {
	ID       string
	SpaceID  string
	ParentID string
	Title    string
	Body     string
	Version  int64
	URL      string
}

// NewClient takes the URL of the site, without the /wiki path.
func NewClient(baseURL, email, token string, timeout time.Duration) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/") + "/wiki/api/v2",
		email:   email,
		token:   token,
		http:    &http.Client{Timeout: timeout},
	}
}

type pageVersion struct {
	Number int64 `json:"number"`
}

type pageBody struct {
	Representation string `json:"representation"`
	Value          string `json:"value"`
}

type pageRequest struct {
	ID       string       `json:"id,omitempty"`
	SpaceID  string       `json:"spaceId,omitempty"`
	Status   string       `json:"status"`
	Title    string       `json:"title"`
	ParentID string       `json:"parentId,omitempty"`
	Body     pageBody     `json:"body"`
	Version  *pageVersion `json:"version,omitempty"`
}

type pageResponse struct {
	ID       string      `json:"id"`
	Status   string      `json:"status"`
	Title    string      `json:"title"`
	SpaceID  string      `json:"spaceId"`
	ParentID string      `json:"parentId"`
	Version  pageVersion `json:"version"`
	Body     struct {
		Storage pageBody `json:"storage"`
	} `json:"body"`
	Links struct {
		Base  string `json:"base"`
		WebUI string `json:"webui"`
	} `json:"_links"`
}

func (r *pageResponse) page() *Page {
	return &Page{
		ID:       r.ID,
		SpaceID:  r.SpaceID,
		ParentID: r.ParentID,
		Title:    r.Title,
		Body:     r.Body.Storage.Value,
		Version:  r.Version.Number,
		URL:      r.Links.Base + r.Links.WebUI,
	}
}

type space struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

func (c *Client) SpaceID(ctx context.Context, key string) (string, error) {
	var out struct {
		Results []space `json:"results"`
	}
	if err := c.do(ctx, http.MethodGet, "/spaces?keys="+url.QueryEscape(key), nil, &out); err != nil {
		return "", err
	}
	if len(out.Results) == 0 {
		return "", fmt.Errorf("space %q: %w", key, ErrNotFound)
	}
	return out.Results[0].ID, nil
}

func (c *Client) SpaceKey(ctx context.Context, id string) (string, error) {
	var out space
	if err := c.do(ctx, http.MethodGet, "/spaces/"+url.PathEscape(id), nil, &out); err != nil {
		return "", err
	}
	return out.Key, nil
}

func (c *Client) ReadPage(ctx context.Context, id string) (*Page, error) {
	var out pageResponse
	if err := c.do(ctx, http.MethodGet, pagePath(id)+"?body-format=storage", nil, &out); err != nil {
		return nil, err
	}
	if out.Status == "trashed" || out.Status == "deleted" {
		return nil, fmt.Errorf("page %s is %s: %w", id, out.Status, ErrNotFound)
	}
	return out.page(), nil
}

// CreatePage publishes p in the space p.SpaceID. The returned page has no body.
func (c *Client) CreatePage(ctx context.Context, p *Page) (*Page, error) {
	req := newPageRequest(p)
	req.SpaceID = p.SpaceID

	var out pageResponse
	if err := c.do(ctx, http.MethodPost, "/pages", req, &out); err != nil {
		return nil, err
	}
	return out.page(), nil
}

// UpdatePage overwrites the title, the parent and the body of the page p.ID,
// whatever its current version. The returned page has no body.
func (c *Client) UpdatePage(ctx context.Context, p *Page) (*Page, error) {
	current, err := c.ReadPage(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	req := newPageRequest(p)
	req.ID = p.ID
	req.Version = &pageVersion{Number: current.Version + 1}

	var out pageResponse
	if err := c.do(ctx, http.MethodPut, pagePath(p.ID), req, &out); err != nil {
		return nil, err
	}
	return out.page(), nil
}

// DeletePage moves the page to the trash.
func (c *Client) DeletePage(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, pagePath(id), nil, nil)
}

func pagePath(id string) string {
	return "/pages/" + url.PathEscape(id)
}

func newPageRequest(p *Page) *pageRequest {
	return &pageRequest{
		Status:   "current",
		Title:    p.Title,
		ParentID: p.ParentID,
		Body:     pageBody{Representation: "storage", Value: p.Body},
	}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var reqBody io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reqBody)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.email, c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%s %s: %w", method, path, ErrNotFound)
	case resp.StatusCode >= 300:
		return fmt.Errorf("%s %s: api error %d: %s", method, path, resp.StatusCode, respBody)
	case out == nil:
		return nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return fmt.Errorf("%s %s: decode response: %w", method, path, err)
	}
	return nil
}
