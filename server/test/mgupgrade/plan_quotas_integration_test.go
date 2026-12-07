//go:build integration

package mgupgrade

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 由 scripts/verify-model-gateway-upgrade.sh 调用，验证 preimg 二进制在完全迁移库上可正常读取套餐配额。
func TestPlanQuotasRollingUpgrade(t *testing.T) {
	if os.Getenv("OPENGENT_TEST_MG_UPGRADE") != "1" {
		t.Skip("set OPENGENT_TEST_MG_UPGRADE=1 (run scripts/verify-model-gateway-upgrade.sh)")
	}
	binDir := os.Getenv("OPENGENT_TEST_MG_UPGRADE_BIN")
	adminURL := os.Getenv("OPENGENT_TEST_MG_UPGRADE_DB")
	preVersion := os.Getenv("OPENGENT_TEST_MG_UPGRADE_PREIMG_VERSION")
	if binDir == "" || adminURL == "" || preVersion == "" {
		t.Fatal("OPENGENT_TEST_MG_UPGRADE_BIN, OPENGENT_TEST_MG_UPGRADE_DB and OPENGENT_TEST_MG_UPGRADE_PREIMG_VERSION are required")
	}
	if preVersion >= "20261023150000" {
		t.Fatalf("preimg last migration %s is not before 20261023150000_custom_images", preVersion)
	}
	serverDir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	newVersion := latestMigration(t, filepath.Join(serverDir, "internal/store/migrations"))
	dbName := fmt.Sprintf("mgup_quota_%d", time.Now().UnixNano())
	admin := sqlDB{t: t, url: adminURL}
	admin.exec("CREATE DATABASE " + dbName)
	t.Cleanup(func() { admin.exec("DROP DATABASE IF EXISTS " + dbName + " WITH (FORCE)") })
	dbURL := strings.Replace(adminURL, "/"+dbPath(adminURL)+"?", "/"+dbName+"?", 1)
	d := sqlDB{t: t, url: dbURL}
	step := func(format string, args ...any) { t.Logf("STEP "+format, args...) }

	h := newHarness(t, binDir, dbURL)
	h.startServer("preimg", nil)
	h.startGateway("preimg", nil)
	if v := d.version(); v != preVersion {
		t.Fatalf("preimg schema version %s, want %s", v, preVersion)
	}
	pre := api{t: t, base: "http://" + h.ports.gatewayHTTP}
	super := pre.firstLogin(superEmail, superPass, superPass+"-x")
	ten := pre.must(http.StatusCreated, http.MethodPost, "/tenants",
		map[string]any{"name": "Acme", "slug": "acme", "admin": map[string]any{"email": "admin@acme.test", "name": "Admin"}}, super, "")
	adminTok := pre.firstLogin("admin@acme.test", ten.str("admin", "initial_password"), "Admin-Pass-123456")
	planBefore := pre.must(http.StatusOK, http.MethodGet, "/plans", nil, super, "")
	step("1: preimg server+gateway on schema %s, tenant acme created; GET /plans %s", preVersion, compact(planBefore.body["items"]))

	h2 := *h
	h2.server, h2.gw = nil, nil
	h2.ports.serverHTTP, h2.ports.enroll = freeAddr(t), freeAddr(t)
	h2.startServer("new", nil)
	newServer := h2.server
	t.Cleanup(newServer.stop)
	if v := d.version(); v != newVersion {
		t.Fatalf("schema after the upgrade %s, want %s", v, newVersion)
	}
	if q := d.scalar(`SELECT default_quotas ?| ARRAY['custom_images', 'image_storage_gib', 'image_build_minutes'] FROM plans WHERE id = 'pln_default'`); q != "false" {
		t.Fatalf("pln_default default_quotas still holds image quotas: %s", d.scalar(`SELECT default_quotas::text FROM plans WHERE id = 'pln_default'`))
	}
	preWindow := func(when string) {
		t.Helper()
		pre.must(http.StatusOK, http.MethodGet, "/tenants/acme", nil, adminTok, "")
		pre.must(http.StatusOK, http.MethodGet, "/plans", nil, super, "")
		pre.must(http.StatusOK, http.MethodGet, "/quotas", nil, adminTok, "acme")
		slug := fmt.Sprintf("rolling-%d", time.Now().UnixNano()%1_000_000)
		pre.must(http.StatusCreated, http.MethodPost, "/projects", map[string]any{"name": slug, "slug": slug}, adminTok, "acme")
		t.Logf("%s: preimg GET /tenants/acme, GET /plans, GET /quotas 200; POST /projects 201", when)
	}
	preWindow("migrated schema")

	nw := api{t: t, base: "http://" + h2.ports.serverHTTP}
	superNew, adminNew := super, adminTok
	wantImages := map[string]float64{"custom_images": 10, "image_storage_gib": 20, "image_build_minutes": 600}
	checkNew := func(when string, want map[string]float64) {
		t.Helper()
		tq := quotaMap(t, nw.must(http.StatusOK, http.MethodGet, "/tenants/acme", nil, adminNew, "").body["quotas"])
		pq := map[string]any{}
		for _, p := range nw.must(http.StatusOK, http.MethodGet, "/plans", nil, superNew, "").body["items"].([]any) {
			if m := p.(map[string]any); m["id"] == "pln_default" {
				pq = quotaMap(t, m["default_quotas"])
			}
		}
		img, _ := nw.must(http.StatusOK, http.MethodGet, "/quotas", nil, adminNew, "acme").body["images"].(map[string]any)
		for k, v := range want {
			if tq[k] != v || pq[k] != v {
				t.Fatalf("%s: %s = tenant %v / plan %v, want %v", when, k, tq[k], pq[k], v)
			}
		}
		if tq["member_instances"] != float64(3) || pq["member_instances"] != float64(3) {
			t.Fatalf("%s: member_instances tenant %v / plan %v", when, tq["member_instances"], pq["member_instances"])
		}
		if img["custom_images_limit"] != want["custom_images"] || img["storage_limit_gib"] != want["image_storage_gib"] ||
			img["build_minutes_limit"] != want["image_build_minutes"] {
			t.Fatalf("%s: GET /quotas images %v", when, img)
		}
	}
	checkNew("new server", wantImages)
	step("2: new server migrated %s -> %s while preimg ran; pln_default default_quotas has no image keys; preimg GET /tenants/acme, /plans, /quotas 200 and POST /projects 201; new server tenant/plan/GET /quotas show custom_images 10, image_storage_gib 20, image_build_minutes 600",
		preVersion, newVersion)

	nw.must(http.StatusOK, http.MethodPatch, "/plans/pln_default", map[string]any{"default_quotas": map[string]any{
		"member_instances": 3, "member_running_instances": 2, "custom_images": 12, "image_storage_gib": 20, "image_build_minutes": 600,
	}}, superNew, "")
	if got := d.scalar(`SELECT image_quotas ->> 'custom_images' FROM plans WHERE id = 'pln_default'`); got != "12" {
		t.Fatalf("image_quotas.custom_images after the new server's PATCH: %s", got)
	}
	preWindow("after the new server's plan update")
	pre.must(http.StatusOK, http.MethodPatch, "/plans/pln_default", map[string]any{"default_quotas": map[string]any{
		"member_instances": 4, "member_running_instances": 2,
	}}, super, "")
	want := map[string]float64{"custom_images": 12, "image_storage_gib": 20, "image_build_minutes": 600}
	if tq := quotaMap(t, nw.must(http.StatusOK, http.MethodGet, "/tenants/acme", nil, adminNew, "").body["quotas"]); tq["member_instances"] != float64(4) || tq["custom_images"] != float64(12) {
		t.Fatalf("after preimg's plan update the new server sees %v", tq)
	}
	nw.must(http.StatusOK, http.MethodPatch, "/plans/pln_default", map[string]any{"default_quotas": map[string]any{
		"member_instances": 3, "member_running_instances": 2, "custom_images": 12, "image_storage_gib": 20, "image_build_minutes": 600,
	}}, superNew, "")
	checkNew("after both plan updates", want)
	step("2: new server PATCH /plans/pln_default custom_images=12 -> image_quotas, preimg still 200/201; preimg PATCH of the plan (member_instances 4) kept the image quotas")
	reportErrors(t, h.server, h.gw, newServer)
	h.stopAll()
	newServer.stop()

	out := gooseDownTo(t, serverDir, dbURL, beforePlanImageQuotas)
	if d.columnExists("plans", "image_quotas") {
		t.Fatalf("plans.image_quotas survived down-to %s", beforePlanImageQuotas)
	}
	if got := d.scalar(`SELECT default_quotas ->> 'custom_images' FROM plans WHERE id = 'pln_default'`); got != "12" {
		t.Fatalf("default_quotas.custom_images after down: %s", got)
	}
	h.startServer("new", nil)
	if got := d.scalar(`SELECT image_quotas::text FROM plans WHERE id = 'pln_default'`); got != `{"custom_images": 12, "image_storage_gib": 20, "image_build_minutes": 600}` {
		t.Fatalf("image_quotas after the second upgrade: %s", got)
	}
	nw = api{t: t, base: "http://" + h.ports.serverHTTP}
	checkNew("down and up again", want)
	step("3: goose down-to %s (%d migrations) merged the image quotas back into default_quotas; upgrading again moved them out with the same values",
		beforePlanImageQuotas, len(lines(out, "OK")))
	h.stopServer()

	gooseDownTo(t, serverDir, dbURL, preVersion)
	h.startServer("preimg", nil)
	h.startGateway("preimg", nil)
	preWindow("down-to preimg")
	step("4: goose down-to %s and preimg: GET /tenants/acme, /plans, /quotas 200, POST /projects 201", preVersion)
	time.Sleep(3 * time.Second)
	reportErrors(t, h.server, h.gw)
}

const beforePlanImageQuotas = "20261024010000"

func quotaMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("quotas: %v", v)
	}
	return m
}

func compact(v any) string {
	s := fmt.Sprint(v)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
