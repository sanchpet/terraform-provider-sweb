package provider

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/sanchpet/sweb-go-sdk/vps"
)

// TestRefreshInputsDatacenter is a cheap unit test (no TF_ACC): a reported
// datacenter id refreshes state, an unreported one (0) keeps the current value.
func TestRefreshInputsDatacenter(t *testing.T) {
	m := vpsModel{Datacenter: types.Int64Value(1)}
	refreshInputs(&m, vps.VPS{DatacenterID: 2})
	if got := m.Datacenter.ValueInt64(); got != 2 {
		t.Fatalf("datacenter = %d, want 2", got)
	}
	refreshInputs(&m, vps.VPS{})
	if got := m.Datacenter.ValueInt64(); got != 2 {
		t.Fatalf("datacenter = %d, want 2 kept when the API reports none", got)
	}
}

// TestAccVPSResource exercises the full Terraform lifecycle against the mock
// SpaceWeb backend: create via the configurator, an implicit clean-plan check,
// then import (which reconstructs the node in plan-mode) and destroy.
//
// Requires TF_ACC=1 and a terraform binary on PATH.
func TestAccVPSResource(t *testing.T) {
	mock := newMockSweb()
	defer mock.Close()

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{ // create + implicit post-apply clean plan
				Config: testAccVPSConfig(mock.URL),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("sweb_vps.test", "billing_id"),
					resource.TestCheckResourceAttrSet("sweb_vps.test", "uid"),
					resource.TestCheckResourceAttr("sweb_vps.test", "name", "tf-acc"),
					resource.TestCheckResourceAttr("sweb_vps.test", "ip", "203.0.113.50"),
					resource.TestCheckResourceAttr("sweb_vps.test", "running", "true"),
				),
			},
			{ // rename: alias change must be an in-place update, never a replacement
				Config: testAccVPSConfigRenamed(mock.URL),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("sweb_vps.test", plancheck.ResourceActionUpdate),
						// A rename must not churn the stable computed fields: they stay known
						// (UseStateForUnknown), not "known after apply".
						plancheck.ExpectKnownValue("sweb_vps.test", tfjsonpath.New("uid"), knownvalue.StringExact("uid-1")),
						plancheck.ExpectKnownValue("sweb_vps.test", tfjsonpath.New("ip"), knownvalue.StringExact("203.0.113.50")),
						plancheck.ExpectKnownValue("sweb_vps.test", tfjsonpath.New("running"), knownvalue.Bool(true)),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("sweb_vps.test", "alias", "tf-acc-renamed"),
					resource.TestCheckResourceAttr("sweb_vps.test", "name", "tf-acc-renamed"),
				),
			},
			{ // import: reconstructs in plan-mode, so configurator inputs differ by design
				ResourceName:      "sweb_vps.test",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"cpu", "ram", "disk", "category", "plan", "timeouts",
				},
			},
		},
	})
}

func testAccVPSConfig(endpoint string) string {
	return fmt.Sprintf(`
provider "sweb" {
  endpoint = %[1]q
  token    = "test-token"
}

resource "sweb_vps" "test" {
  cpu          = 2
  ram          = 6
  disk         = 15
  category     = 1
  distributive = 164
  datacenter   = 1
  alias        = "tf-acc"
}
`, endpoint)
}

// testAccVPSConfigRenamed is testAccVPSConfig with only the alias changed — the
// input that the provider updates in place.
func testAccVPSConfigRenamed(endpoint string) string {
	return fmt.Sprintf(`
provider "sweb" {
  endpoint = %[1]q
  token    = "test-token"
}

resource "sweb_vps" "test" {
  cpu          = 2
  ram          = 6
  disk         = 15
  category     = 1
  distributive = 164
  datacenter   = 1
  alias        = "tf-acc-renamed"
}
`, endpoint)
}

// TestAccVPSResourceResize exercises the in-place resize: changing `plan` must be
// an Update (changePlan), never a replacement, and the stable computed fields
// stay known.
func TestAccVPSResourceResize(t *testing.T) {
	mock := newMockSweb()
	defer mock.Close()

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccVPSConfigPlan(mock.URL, 379),
				Check:  resource.TestCheckResourceAttr("sweb_vps.test", "plan", "379"),
			},
			{ // resize: plan change is an in-place update, not a replacement
				Config: testAccVPSConfigPlan(mock.URL, 228),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("sweb_vps.test", plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue("sweb_vps.test", tfjsonpath.New("uid"), knownvalue.StringExact("uid-1")),
					},
				},
				Check: resource.TestCheckResourceAttr("sweb_vps.test", "plan", "228"),
			},
		},
	})
}

// TestAccVPSResourceDiskShrink verifies the provider refuses to shrink the disk
// with a clear error, before hitting the API.
func TestAccVPSResourceDiskShrink(t *testing.T) {
	mock := newMockSweb()
	defer mock.Close()

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: testAccVPSConfig(mock.URL)}, // configurator, disk = 15
			{
				Config:      testAccVPSConfigDisk(mock.URL, 10), // shrink 15 → 10
				ExpectError: regexp.MustCompile("Disk cannot be shrunk"),
			},
		},
	})
}

func testAccVPSConfigPlan(endpoint string, plan int) string {
	return fmt.Sprintf(`
provider "sweb" {
  endpoint = %[1]q
  token    = "test-token"
}

resource "sweb_vps" "test" {
  plan         = %[2]d
  distributive = 164
  datacenter   = 1
  alias        = "tf-acc"
}
`, endpoint, plan)
}

func testAccVPSConfigDisk(endpoint string, disk int) string {
	return fmt.Sprintf(`
provider "sweb" {
  endpoint = %[1]q
  token    = "test-token"
}

resource "sweb_vps" "test" {
  cpu          = 2
  ram          = 6
  disk         = %[2]d
  category     = 1
  distributive = 164
  datacenter   = 1
  alias        = "tf-acc"
}
`, endpoint, disk)
}

// TestAccVPSResourceConcurrentCreate creates several nodes in one apply. Terraform
// provisions independent resources concurrently, which would race the List-diff
// correlation (each create could adopt another's new node) — createMu serializes
// the create window so every node keeps its own identity. Guards that regression:
// each instance's reported name matches the alias it was created with.
func TestAccVPSResourceConcurrentCreate(t *testing.T) {
	mock := newMockSweb()
	defer mock.Close()

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccVPSConfigFleet(mock.URL),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("sweb_vps.node.0", "name", "tf-acc-0"),
					resource.TestCheckResourceAttr("sweb_vps.node.1", "name", "tf-acc-1"),
					resource.TestCheckResourceAttr("sweb_vps.node.2", "name", "tf-acc-2"),
					resource.TestCheckResourceAttrSet("sweb_vps.node.0", "billing_id"),
					resource.TestCheckResourceAttrSet("sweb_vps.node.1", "billing_id"),
					resource.TestCheckResourceAttrSet("sweb_vps.node.2", "billing_id"),
				),
			},
		},
	})
}

func testAccVPSConfigFleet(endpoint string) string {
	return fmt.Sprintf(`
provider "sweb" {
  endpoint = %[1]q
  token    = "test-token"
}

resource "sweb_vps" "node" {
  count        = 3
  plan         = 379
  distributive = 164
  datacenter   = 1
  alias        = "tf-acc-${count.index}"
}
`, endpoint)
}
