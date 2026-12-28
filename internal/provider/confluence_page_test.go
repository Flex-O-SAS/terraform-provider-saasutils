package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"terraform-provider-saasutils/internal/confluenceapi"
)

// confluenceMock is an in-memory Confluence Cloud API v2 holding one space
// (key "platform", id "720901").
type confluenceMock struct {
	mu     sync.Mutex
	pages  map[string]*confluenceapi.Page
	nextID int
	puts   int
}

func newConfluenceMock(t *testing.T, pages ...*confluenceapi.Page) (*confluenceMock, *httptest.Server) {
	t.Helper()
	m := &confluenceMock{pages: map[string]*confluenceapi.Page{}, nextID: 1000}
	for _, p := range pages {
		m.pages[p.ID] = p
	}
	srv := httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(srv.Close)
	return m, srv
}

func (m *confluenceMock) page(id string) confluenceapi.Page {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.pages[id]
}

// edit simulates a manual edit in the Confluence UI.
func (m *confluenceMock) edit(id, body string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pages[id]
	p.Body = &confluenceapi.Body{Storage: &confluenceapi.Storage{Value: body, Representation: "storage"}}
	p.Version = &confluenceapi.Version{Number: p.VersionNumber() + 1}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (m *confluenceMock) handle(w http.ResponseWriter, r *http.Request) {
	if u, p, ok := r.BasicAuth(); !ok || u != "bot@example.com" || p != "secret" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "unauthorized"})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	const pagesPath = "/wiki/api/v2/pages"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/wiki/api/v2/spaces":
		res := []confluenceapi.Space{}
		if r.URL.Query().Get("keys") == "platform" {
			res = append(res, confluenceapi.Space{ID: "720901", Key: "platform"})
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": res})

	case r.Method == http.MethodGet && r.URL.Path == "/wiki/api/v2/spaces/720901":
		writeJSON(w, http.StatusOK, confluenceapi.Space{ID: "720901", Key: "platform"})

	case r.Method == http.MethodGet && r.URL.Path == pagesPath:
		q := r.URL.Query()
		res := []confluenceapi.Page{}
		for _, p := range m.pages {
			if p.SpaceID == q.Get("space-id") && p.Title == q.Get("title") && p.Status == q.Get("status") {
				light := *p
				light.Body = nil
				res = append(res, light)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": res})

	case r.Method == http.MethodPost && r.URL.Path == pagesPath:
		var req confluenceapi.PageRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, p := range m.pages {
			if p.SpaceID == req.SpaceID && p.Title == req.Title && p.Status == "current" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"message": "A page with this title already exists"})
				return
			}
		}
		m.nextID++
		p := &confluenceapi.Page{
			ID: strconv.Itoa(m.nextID), Status: "current", Title: req.Title, SpaceID: req.SpaceID,
			ParentID: req.ParentID, Version: &confluenceapi.Version{Number: 1},
			Body: &confluenceapi.Body{Storage: req.Body},
		}
		m.pages[p.ID] = p
		writeJSON(w, http.StatusOK, p)

	case strings.HasPrefix(r.URL.Path, pagesPath+"/"):
		id := strings.TrimPrefix(r.URL.Path, pagesPath+"/")
		p, ok := m.pages[id]
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, p)
		case http.MethodPut:
			var req confluenceapi.PageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.ID != id {
				writeJSON(w, http.StatusBadRequest, map[string]any{"message": "id: must not be null"})
				return
			}
			if req.Version == nil || req.Version.Number != p.VersionNumber()+1 {
				writeJSON(w, http.StatusConflict, map[string]any{"message": "version conflict"})
				return
			}
			m.puts++
			p.Title, p.ParentID, p.Version = req.Title, req.ParentID, req.Version
			p.Body = &confluenceapi.Body{Storage: req.Body}
			writeJSON(w, http.StatusOK, p)
		case http.MethodDelete:
			p.Status = "trashed"
			w.WriteHeader(http.StatusNoContent)
		}

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "no route"})
	}
}

func confluencePageConfig(url, title, parent, body string) string {
	return fmt.Sprintf(`
provider "saasutils" {
  confluence {
    site  = %q
    user  = "bot@example.com"
    token = "secret"
  }
}

resource "saasutils_confluence_page" "test" {
  space  = "platform"
  parent = %q
  title  = %q
  body   = %q
}
`, url, parent, title, body)
}

func checkMock(m *confluenceMock, id string, version int, body string) resource.TestCheckFunc {
	return func(_ *terraform.State) error {
		p := m.page(id)
		if p.VersionNumber() != version || p.StorageValue() != body {
			return fmt.Errorf("page %s: got version %d body %q, want version %d body %q",
				id, p.VersionNumber(), p.StorageValue(), version, body)
		}
		return nil
	}
}

// An existing page is adopted, updated, restored after a manual edit, then
// trashed on destroy.
func TestAccConfluencePage_adopt_mock(t *testing.T) {
	m, srv := newConfluenceMock(t, &confluenceapi.Page{
		ID: "42", Status: "current", Title: "Droits d'accès (prd)", SpaceID: "720901", ParentID: "100",
		Version: &confluenceapi.Version{Number: 5},
		Body:    &confluenceapi.Body{Storage: &confluenceapi.Storage{Value: "<p>old</p>", Representation: "storage"}},
	})
	name := "saasutils_confluence_page.test"
	cfg := func(body string) string { return confluencePageConfig(srv.URL, "Droits d'accès (prd)", "100", body) }

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(_ *terraform.State) error {
			if s := m.page("42").Status; s != "trashed" {
				return fmt.Errorf("page 42 status %q after destroy, want trashed", s)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: cfg("<p>v1</p>"),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(name, "id", "42"),
					resource.TestCheckResourceAttr(name, "version", "6"),
					resource.TestCheckResourceAttr(name, "url", srv.URL+"/wiki/spaces/platform/pages/42"),
					checkMock(m, "42", 6, "<p>v1</p>"),
				),
			},
			{
				Config: cfg("<p>v2</p>"),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(name, "version", "7"),
					checkMock(m, "42", 7, "<p>v2</p>"),
				),
			},
			{
				// Manual edit in Confluence: the next apply restores the configured body.
				PreConfig: func() { m.edit("42", "<p>manual</p>") },
				Config:    cfg("<p>v2</p>"),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(name, "version", "9"),
					checkMock(m, "42", 9, "<p>v2</p>"),
				),
			},
			{
				ResourceName:            name,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"body"},
			},
		},
	})
}

// A missing page is created; no update is sent when nothing changes.
func TestAccConfluencePage_create_mock(t *testing.T) {
	m, srv := newConfluenceMock(t)
	name := "saasutils_confluence_page.test"
	cfg := confluencePageConfig(srv.URL, "demo-accounts", "335183877", "<p>demo</p>")

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(name, "id", "1001"),
					resource.TestCheckResourceAttr(name, "version", "1"),
					resource.TestCheckResourceAttr(name, "parent", "335183877"),
					checkMock(m, "1001", 1, "<p>demo</p>"),
				),
			},
			{
				Config:   cfg,
				PlanOnly: true,
			},
		},
	})
	if m.puts != 0 {
		t.Fatalf("got %d PUT, want 0", m.puts)
	}
}

// A page with the same title under another parent is not taken over.
func TestAccConfluencePage_parentMismatch_mock(t *testing.T) {
	_, srv := newConfluenceMock(t, &confluenceapi.Page{
		ID: "7", Status: "current", Title: "demo-accounts", SpaceID: "720901", ParentID: "999",
		Version: &confluenceapi.Version{Number: 3},
		Body:    &confluenceapi.Body{Storage: &confluenceapi.Storage{Value: "<p>x</p>", Representation: "storage"}},
	})

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      confluencePageConfig(srv.URL, "demo-accounts", "335183877", "<p>demo</p>"),
				ExpectError: regexp.MustCompile(`already exists in space platform under parent\s+999`),
			},
		},
	})
}
