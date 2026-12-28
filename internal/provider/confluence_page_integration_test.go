package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"terraform-provider-saasutils/internal/confluenceapi"
)

// Integration tests against a real Confluence Cloud site. They run with
// TF_ACC=1 and the variables below, and are skipped otherwise:
//
//	CONFLUENCE_SITE        site host name, e.g. example.atlassian.net
//	CONFLUENCE_USER        Atlassian account email
//	CONFLUENCE_TOKEN       API token, or CONFLUENCE_TOKEN_FILE: path of a file holding it
//	CONFLUENCE_SPACE       space key
//	CONFLUENCE_PARENT      id of the page (or folder) under which test pages are created
//
// Each test creates its pages with a unique title and trashes them at the end.

const integrationResource = "saasutils_confluence_page.test"

type confluenceIntegration struct {
	site, user, space, parent string
	client                    *confluenceapi.Client
}

func newConfluenceIntegration(t *testing.T) *confluenceIntegration {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("TF_ACC not set")
	}
	ci := &confluenceIntegration{
		site:   os.Getenv("CONFLUENCE_SITE"),
		user:   os.Getenv("CONFLUENCE_USER"),
		space:  os.Getenv("CONFLUENCE_SPACE"),
		parent: os.Getenv("CONFLUENCE_PARENT"),
	}
	token := os.Getenv("CONFLUENCE_TOKEN")
	if f := os.Getenv("CONFLUENCE_TOKEN_FILE"); token == "" && f != "" {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("CONFLUENCE_TOKEN_FILE: %v", err)
		}
		token = strings.TrimSpace(string(data))
	}
	if ci.site == "" || ci.user == "" || token == "" || ci.space == "" || ci.parent == "" {
		t.Skip("CONFLUENCE_SITE, CONFLUENCE_USER, CONFLUENCE_TOKEN(_FILE), CONFLUENCE_SPACE and CONFLUENCE_PARENT are required")
	}
	// The token reaches the provider as a sensitive variable, never in the config text.
	t.Setenv("TF_VAR_confluence_token", token)
	ci.client = confluenceapi.NewClient(ci.site, ci.user, token, 60*time.Second)
	return ci
}

// title returns a unique page title, with an accent like the real pages.
func (ci *confluenceIntegration) title(t *testing.T, suffix string) string {
	return fmt.Sprintf("saasutils test %s — %s %s", t.Name(), suffix, strconv.FormatInt(time.Now().UnixNano(), 36))
}

func (ci *confluenceIntegration) config(title, body string) string {
	return fmt.Sprintf(`
variable "confluence_token" {
  type      = string
  sensitive = true
}

provider "saasutils" {
  confluence {
    site  = %q
    user  = %q
    token = var.confluence_token
  }
}

resource "saasutils_confluence_page" "test" {
  space  = %q
  parent = %q
  title  = %q
  body   = %q
}
`, ci.site, ci.user, ci.space, ci.parent, title, body)
}

// cleanup trashes, at the end of the test, any current page left with this title.
func (ci *confluenceIntegration) cleanup(t *testing.T, titles ...string) {
	t.Cleanup(func() {
		ctx := context.Background()
		spaceID, err := ci.client.GetSpaceID(ctx, ci.space)
		if err != nil {
			t.Logf("cleanup: %v", err)
			return
		}
		for _, title := range titles {
			p, err := ci.client.FindPage(ctx, spaceID, title)
			if errors.Is(err, confluenceapi.ErrNotFound) {
				continue
			}
			if err == nil {
				err = ci.client.DeletePage(ctx, p.ID)
			}
			if err != nil {
				t.Logf("cleanup of %q: %v", title, err)
			}
		}
	})
}

// checkRemote reads the page from Confluence and checks its title, version,
// parent and that its body holds marker (Confluence normalizes the storage format).
func (ci *confluenceIntegration) checkRemote(title string, version int, marker string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[integrationResource]
		if !ok {
			return fmt.Errorf("%s not in state", integrationResource)
		}
		p, err := ci.client.GetPage(context.Background(), rs.Primary.ID)
		if err != nil {
			return err
		}
		switch {
		case p.Title != title:
			return fmt.Errorf("remote title %q, want %q", p.Title, title)
		case p.VersionNumber() != version:
			return fmt.Errorf("remote version %d, want %d", p.VersionNumber(), version)
		case p.ParentID != ci.parent:
			return fmt.Errorf("remote parent %s, want %s", p.ParentID, ci.parent)
		case !strings.Contains(p.StorageValue(), marker):
			return fmt.Errorf("remote body %q does not contain %q", p.StorageValue(), marker)
		}
		return nil
	}
}

// checkTrashed fails while a page of the destroyed resource is still current.
func (ci *confluenceIntegration) checkTrashed(id *string) resource.TestCheckFunc {
	return func(_ *terraform.State) error {
		if *id == "" {
			return fmt.Errorf("page id not captured")
		}
		p, err := ci.client.GetPage(context.Background(), *id)
		if errors.Is(err, confluenceapi.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if p.Status == "current" {
			return fmt.Errorf("page %s still current after destroy", *id)
		}
		return nil
	}
}

func captureID(id *string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[integrationResource]
		if !ok {
			return fmt.Errorf("%s not in state", integrationResource)
		}
		*id = rs.Primary.ID
		return nil
	}
}

// Full lifecycle of a new page: create, update, revert of a manual edit,
// rename, import, destroy.
func TestIntegrationConfluencePage_lifecycle(t *testing.T) {
	ci := newConfluenceIntegration(t)
	name := integrationResource
	title := ci.title(t, "création")
	renamed := ci.title(t, "renommée")
	ci.cleanup(t, title, renamed)

	var id string
	body := func(marker string) string {
		return fmt.Sprintf(`<p>Page générée par les tests d'intégration.</p><p>%s</p>`, marker)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             ci.checkTrashed(&id),
		Steps: []resource.TestStep{
			{
				Config: ci.config(title, body("marker-v1")),
				Check: resource.ComposeTestCheckFunc(
					captureID(&id),
					resource.TestCheckResourceAttr(name, "version", "1"),
					resource.TestCheckResourceAttrWith(name, "url", func(v string) error {
						if want := fmt.Sprintf("https://%s/wiki/spaces/%s/pages/%s", ci.site, ci.space, id); v != want {
							return fmt.Errorf("url %q, want %q", v, want)
						}
						return nil
					}),
					ci.checkRemote(title, 1, "marker-v1"),
				),
			},
			{
				// No change: the normalized body read back must not show a diff.
				Config:   ci.config(title, body("marker-v1")),
				PlanOnly: true,
			},
			{
				Config: ci.config(title, body("marker-v2")),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(name, "version", "2"),
					ci.checkRemote(title, 2, "marker-v2"),
				),
			},
			{
				// Manual edit in Confluence: the apply restores the configured body.
				PreConfig: func() {
					ctx := context.Background()
					p, err := ci.client.GetPage(ctx, id)
					if err != nil {
						t.Fatalf("manual edit: %v", err)
					}
					_, err = ci.client.UpdatePage(ctx, id, confluenceapi.PageRequest{
						Status: "current", Title: p.Title, SpaceID: p.SpaceID, ParentID: p.ParentID,
						Body:    &confluenceapi.Storage{Value: "<p>manual-edit</p>", Representation: "storage"},
						Version: &confluenceapi.Version{Number: p.VersionNumber() + 1},
					})
					if err != nil {
						t.Fatalf("manual edit: %v", err)
					}
				},
				Config: ci.config(title, body("marker-v2")),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr(name, "version", "4"),
					ci.checkRemote(title, 4, "marker-v2"),
				),
			},
			{
				// Rename in place: same page, the url does not depend on the title.
				Config: ci.config(renamed, body("marker-v2")),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttrPtr(name, "id", &id),
					resource.TestCheckResourceAttr(name, "version", "5"),
					ci.checkRemote(renamed, 5, "marker-v2"),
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

// An existing page is adopted on create (migration from confluence_content):
// same id, new version, configured body.
func TestIntegrationConfluencePage_adopt(t *testing.T) {
	ci := newConfluenceIntegration(t)
	name := integrationResource
	title := ci.title(t, "existante")
	ci.cleanup(t, title)

	var existingID string
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             ci.checkTrashed(&existingID),
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					ctx := context.Background()
					spaceID, err := ci.client.GetSpaceID(ctx, ci.space)
					if err != nil {
						t.Fatalf("setup: %v", err)
					}
					p, err := ci.client.CreatePage(ctx, confluenceapi.PageRequest{
						Status: "current", Title: title, SpaceID: spaceID, ParentID: ci.parent,
						Body: &confluenceapi.Storage{Value: "<p>created outside Terraform</p>", Representation: "storage"},
					})
					if err != nil {
						t.Fatalf("setup: %v", err)
					}
					existingID = p.ID
				},
				Config: ci.config(title, "<p>adopted-marker</p>"),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttrPtr(name, "id", &existingID),
					resource.TestCheckResourceAttr(name, "version", "2"),
					ci.checkRemote(title, 2, "adopted-marker"),
				),
			},
		},
	})
}
