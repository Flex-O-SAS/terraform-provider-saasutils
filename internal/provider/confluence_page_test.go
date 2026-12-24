package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

type confluenceMockPage struct {
	title, parentID, body, status string
	version                       int
}

// confluenceMock is an in-memory Confluence v2 API holding one space
// (key "platform", id "42").
type confluenceMock struct {
	*httptest.Server
	mu     sync.Mutex
	pages  map[string]*confluenceMockPage
	writes int
}

func newConfluenceMock(t *testing.T) *confluenceMock {
	t.Helper()
	m := &confluenceMock{pages: map[string]*confluenceMockPage{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /wiki/api/v2/spaces", func(w http.ResponseWriter, r *http.Request) {
		results := []any{}
		if r.URL.Query().Get("keys") == "platform" {
			results = append(results, map[string]any{"id": "42", "key": "platform"})
		}
		m.reply(w, map[string]any{"results": results})
	})
	mux.HandleFunc("GET /wiki/api/v2/spaces/42", func(w http.ResponseWriter, _ *http.Request) {
		m.reply(w, map[string]any{"id": "42", "key": "platform"})
	})
	mux.HandleFunc("POST /wiki/api/v2/pages", func(w http.ResponseWriter, r *http.Request) {
		m.save(w, r, strconv.Itoa(1000+len(m.pages)))
	})
	mux.HandleFunc("PUT /wiki/api/v2/pages/{id}", func(w http.ResponseWriter, r *http.Request) {
		m.save(w, r, r.PathValue("id"))
	})
	mux.HandleFunc("GET /wiki/api/v2/pages/{id}", func(w http.ResponseWriter, r *http.Request) {
		m.replyPage(w, r.PathValue("id"), r.URL.Query().Get("body-format") == "storage")
	})
	mux.HandleFunc("DELETE /wiki/api/v2/pages/{id}", func(w http.ResponseWriter, r *http.Request) {
		m.pages[r.PathValue("id")].status = "trashed"
		w.WriteHeader(http.StatusNoContent)
	})
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if user, token, _ := r.BasicAuth(); user != "bot@example.com" || token != "fake" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *confluenceMock) reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (m *confluenceMock) replyPage(w http.ResponseWriter, id string, withBody bool) {
	p, ok := m.pages[id]
	if !ok {
		http.Error(w, `{"errors":[{"status":404}]}`, http.StatusNotFound)
		return
	}
	body := map[string]any{}
	if withBody {
		body["storage"] = map[string]any{"representation": "storage", "value": p.body}
	}
	m.reply(w, map[string]any{
		"id": id, "status": p.status, "title": p.title, "spaceId": "42", "parentId": p.parentID,
		"version": map[string]any{"number": p.version},
		"body":    body,
		"_links":  map[string]any{"base": "https://example.atlassian.net/wiki", "webui": "/spaces/platform/pages/" + id},
	})
}

// save rejects a version that is not the next one and rewrites the body, as
// Confluence does.
func (m *confluenceMock) save(w http.ResponseWriter, r *http.Request, id string) {
	var in struct {
		Status, Title, SpaceID, ParentID string
		Body                             struct{ Representation, Value string }
		Version                          struct{ Number int }
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p, exists := m.pages[id]
	if !exists {
		p = &confluenceMockPage{version: 0}
		in.Version.Number = 1
	}
	switch {
	case !exists && in.SpaceID != "42", in.Status != "current", in.Body.Representation != "storage":
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	case in.Version.Number != p.version+1:
		http.Error(w, "version conflict", http.StatusConflict)
		return
	}
	m.pages[id] = &confluenceMockPage{
		title: in.Title, parentID: in.ParentID, status: "current", version: in.Version.Number,
		body: strings.ReplaceAll(strings.TrimSpace(in.Body.Value), "é", "&eacute;"),
	}
	m.writes++
	m.replyPage(w, id, false)
}

func (m *confluenceMock) config(title, body string) string {
	return fmt.Sprintf(`
provider "saasutils" {
  confluence {
    base_url = "%s/"
    email    = "bot@example.com"
    token    = "fake"
  }
}

resource "saasutils_confluence_page" "test" {
  space  = "platform"
  parent = "335183877"
  title  = %q
  body   = %q
}
`, m.URL, title, body)
}

const confluencePage = "saasutils_confluence_page.test"

func TestAccConfluencePage_lifecycle(t *testing.T) {
	m := newConfluenceMock(t)

	// Each step also checks that the following plan is empty, although the
	// stored body differs from the configured one.
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			for id, p := range m.pages {
				if p.status != "trashed" {
					return fmt.Errorf("page %s still exists", id)
				}
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: m.config("prd", "<p>créé</p>\n"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(confluencePage, "id", "1000"),
					resource.TestCheckResourceAttr(confluencePage, "version", "1"),
					resource.TestCheckResourceAttr(confluencePage, "parent", "335183877"),
					resource.TestCheckResourceAttr(confluencePage, "url", "https://example.atlassian.net/wiki/spaces/platform/pages/1000"),
				),
			},
			{
				Config: m.config("prd-saas", "<p>modifié</p>\n"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(confluencePage, "id", "1000"),
					resource.TestCheckResourceAttr(confluencePage, "version", "2"),
					m.checkPage("1000", "prd-saas", "<p>modifi&eacute;</p>"),
				),
			},
			{
				// A manual edit is overwritten.
				PreConfig: func() {
					m.pages["1000"].body = "<p>manual</p>"
					m.pages["1000"].version++
				},
				Config: m.config("prd-saas", "<p>modifié</p>\n"),
				Check:  m.checkPage("1000", "prd-saas", "<p>modifi&eacute;</p>"),
			},
			{
				// The API still returns a page that is in the trash.
				PreConfig: func() { m.pages["1000"].status = "trashed" },
				Config:    m.config("prd-saas", "<p>modifié</p>\n"),
				Check:     resource.TestCheckResourceAttr(confluencePage, "id", "1001"),
			},
		},
	})
}

func (m *confluenceMock) checkPage(id, title, body string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		if p := m.pages[id]; p.title != title || p.body != body {
			return fmt.Errorf("page %s = %q %q, want %q %q", id, p.title, p.body, title, body)
		}
		return nil
	}
}

// An existing page is adopted without being rewritten.
func TestAccConfluencePage_import(t *testing.T) {
	m := newConfluenceMock(t)
	m.pages["777"] = &confluenceMockPage{
		title: "prd-saas", parentID: "335183877", body: "<p>cr&eacute;&eacute;</p>", status: "current", version: 12,
	}
	cfg := m.config("prd-saas", "<p>cr&eacute;&eacute;</p>\n")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:             cfg,
				ResourceName:       confluencePage,
				ImportState:        true,
				ImportStateId:      "777",
				ImportStatePersist: true,
			},
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(confluencePage, "space", "platform"),
					resource.TestCheckResourceAttr(confluencePage, "version", "12"),
					func(*terraform.State) error {
						if m.writes != 0 {
							return fmt.Errorf("%d write(s) on an unchanged page", m.writes)
						}
						return nil
					},
				),
			},
		},
	})
}

func TestAccConfluencePage_incompleteProviderConfig(t *testing.T) {
	m := newConfluenceMock(t)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      strings.Replace(m.config("t", "b"), `token    = "fake"`, "", 1),
			ExpectError: regexp.MustCompile(`Missing: token`),
		}},
	})
}

// Calls the provider directly: moved blocks between resource types need
// Terraform 1.8, and the CI runs 1.4.
func TestConfluencePage_moveFromConfluenceContent(t *testing.T) {
	server, err := testAccProtoV6ProviderFactories["saasutils"]()
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.MoveResourceState(context.Background(), &tfprotov6.MoveResourceStateRequest{
		SourceTypeName: "confluence_content",
		SourceState: &tfprotov6.RawState{JSON: []byte(`{
			"id": "777", "type": "page", "space": "platform", "parent": "335183877", "title": "prd-saas",
			"body": "<p>body</p>", "labels": null, "version": 12, "url": "https://example.atlassian.net/wiki/x"
		}`)},
		TargetTypeName: "saasutils_confluence_page",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		t.Fatalf("%s: %s", d.Summary, d.Detail)
	}

	pageType := tftypes.Object{AttributeTypes: map[string]tftypes.Type{
		"id": tftypes.String, "space": tftypes.String, "parent": tftypes.String, "title": tftypes.String,
		"body": tftypes.String, "version": tftypes.Number, "url": tftypes.String,
	}}
	got, err := resp.TargetState.Unmarshal(pageType)
	if err != nil {
		t.Fatal(err)
	}
	want := tftypes.NewValue(pageType, map[string]tftypes.Value{
		"id":      tftypes.NewValue(tftypes.String, "777"),
		"space":   tftypes.NewValue(tftypes.String, "platform"),
		"parent":  tftypes.NewValue(tftypes.String, "335183877"),
		"title":   tftypes.NewValue(tftypes.String, "prd-saas"),
		"body":    tftypes.NewValue(tftypes.String, "<p>body</p>"),
		"version": tftypes.NewValue(tftypes.Number, 12),
		"url":     tftypes.NewValue(tftypes.String, "https://example.atlassian.net/wiki/x"),
	})
	if !got.Equal(want) {
		t.Errorf("moved state = %s, want %s", got, want)
	}
}
