package admin

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/auth"
	"github.com/UdjinStolboviy/kadr-madia/internal/db"
	"github.com/UdjinStolboviy/kadr-madia/internal/importer"
	"github.com/UdjinStolboviy/kadr-madia/internal/pipeline"
)

// platformPipeline records the calls of the platform routes; the rules of the
// confirmation itself are tested in the pipeline package.
type platformPipeline struct {
	AssetService
	enabled []pipeline.EnablePlatformInput
	by      []string
	off     int
	updates int
	limits  []db.TransformLimits
	purges  []string
}

func (p *platformPipeline) UpdatePlatformBinary(context.Context) (*importer.UpdateResult, error) {
	p.updates++
	return &importer.UpdateResult{Old: "2026.01.01", New: "2026.12.01", Changed: true}, nil
}
func (p *platformPipeline) TransformLimitsOf(context.Context, string) (*pipeline.TransformLimitsView, error) {
	return &pipeline.TransformLimitsView{MaxActive: 8}, nil
}
func (p *platformPipeline) SetTransformLimits(_ context.Context, _ string, l db.TransformLimits) error {
	p.limits = append(p.limits, l)
	return nil
}
func (p *platformPipeline) PurgeTransforms(_ context.Context, _, scope string, _ time.Duration) (int, error) {
	p.purges = append(p.purges, scope)
	return 3, nil
}

func (p *platformPipeline) PlatformSettings(context.Context, string) (*pipeline.PlatformSettingsView, error) {
	return &pipeline.PlatformSettingsView{Installed: true, Enabled: len(p.enabled) > p.off}, nil
}
func (p *platformPipeline) EnablePlatformImports(_ context.Context, _, adminID, _ string, in pipeline.EnablePlatformInput) error {
	p.enabled, p.by = append(p.enabled, in), append(p.by, adminID)
	return nil
}
func (p *platformPipeline) DisablePlatformImports(context.Context, string) error { p.off++; return nil }

func TestPlatformImportsAreOwnerOnlyAndAudited(t *testing.T) {
	pp := &platformPipeline{}
	e := newEnvDev(t, nil, true, func(c *Config) { c.Pipeline = pp })
	owner := &client{e: e}
	owner.login(t, nil)
	pid := owner.do("POST", "/admin/api/projects", map[string]any{"slug": "acme", "name": "Acme"}, true).json(t)["id"].(string)
	enable := "/admin/api/projects/" + pid + "/platform-imports/enable"
	confirm := map[string]any{"ack_version": 1, "ack_terms": true, "ack_rights": true, "slug": "acme", "password": testPassword}

	// Step-up: a wrong password is refused and nothing is enabled.
	bad := map[string]any{}
	for k, v := range confirm {
		bad[k] = v
	}
	bad["password"] = "not-the-password"
	expectProblem(t, owner.do("POST", enable, bad, true), 401, "invalid_credentials")
	if len(pp.enabled) != 0 {
		t.Fatal("enabled with a wrong password")
	}

	// The owner can enable; the accepted confirmation reaches the pipeline and is audited.
	if r := owner.do("POST", enable, confirm, true); r.code != 200 {
		t.Fatalf("enable: %d %s", r.code, r.body)
	}
	if len(pp.enabled) != 1 || !pp.enabled[0].AckTerms || !pp.enabled[0].AckRights || pp.enabled[0].Slug != "acme" || pp.by[0] == "" {
		t.Fatalf("pipeline call: %+v by %v", pp.enabled, pp.by)
	}
	entries, _ := e.store.ListAuditFiltered(context.Background(), db.AuditFilter{ProjectID: pid, Limit: 50})
	var actions []string
	for _, en := range entries {
		actions = append(actions, en.Action)
	}
	if !strings.Contains(strings.Join(actions, ","), "project.platform_imports.enable") {
		t.Fatalf("enable not audited: %v", actions)
	}
	if r := owner.do("POST", "/admin/api/projects/"+pid+"/platform-imports/disable", nil, true); r.code != 200 {
		t.Fatalf("disable: %d %s", r.code, r.body)
	}

	// An admin who is not the owner cannot enable; a viewer cannot either.
	hash, _ := auth.HashPassword(testPassword)
	for _, role := range []string{"admin", "viewer"} {
		email := role + "-second@example.com"
		if err := e.store.CreateAdmin(context.Background(), &db.Admin{ID: db.NewID(db.PrefixAdmin), Email: email, PasswordHash: hash, Role: role, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		c := &client{e: e}
		r := c.do("POST", "/admin/api/auth/login", map[string]any{"email": email, "password": testPassword}, false)
		c.csrf = r.json(t)["csrf_token"].(string)
		expectProblem(t, c.do("POST", enable, confirm, true), 403, "forbidden")
	}
	if len(pp.enabled) != 1 {
		t.Fatalf("a non-owner enabled platform downloads: %d", len(pp.enabled))
	}
}

func TestAgentsCannotEnablePlatformImports(t *testing.T) {
	ae := newAgentEnv(t)
	// Even the highest level with every sensitive grant cannot reach the route.
	ag, _ := ae.issue(t, map[string]any{"name": "full", "level": "full", "approval_mode": "none"})
	expectProblem(t, ag.do("POST", "/admin/api/projects/"+ae.pid+"/platform-imports/enable",
		map[string]any{"ack_version": 1, "ack_terms": true, "ack_rights": true, "slug": "acme", "password": testPassword}, "turn it on"), 403, "insufficient_scope")
	expectProblem(t, ag.do("POST", "/admin/api/projects/"+ae.pid+"/platform-imports/disable", nil, "turn it off"), 403, "insufficient_scope")
	r := ae.admin.do("GET", "/admin/api/audit?actor_type=agent", nil, false)
	if !strings.Contains(string(r.body), "agent.denied") {
		t.Fatalf("denial not audited: %s", r.body)
	}
}

func TestYtDlpUpdateLimitsAndPurgeRoutes(t *testing.T) {
	pp := &platformPipeline{}
	e := newEnvDev(t, nil, true, func(c *Config) { c.Pipeline = pp })
	owner := &client{e: e}
	owner.login(t, nil)
	pid := owner.do("POST", "/admin/api/projects", map[string]any{"slug": "acme", "name": "Acme"}, true).json(t)["id"].(string)
	base := "/admin/api/projects/" + pid

	r := owner.do("POST", base+"/platform-imports/update-binary", nil, true)
	if r.code != 200 || r.json(t)["new"] != "2026.12.01" || pp.updates != 1 {
		t.Fatalf("update: %d %s", r.code, r.body)
	}
	if r := owner.do("PUT", base+"/transform-limits", map[string]any{"max_active": 12, "max_ttl_sec": 7200}, true); r.code != 200 || len(pp.limits) != 1 || pp.limits[0].MaxActive != 12 {
		t.Fatalf("limits: %d %s %+v", r.code, r.body, pp.limits)
	}
	if r := owner.do("POST", base+"/transforms/purge", map[string]any{"scope": "failed"}, true); r.code != 200 || r.json(t)["deleted"].(float64) != 3 {
		t.Fatalf("purge: %d %s", r.code, r.body)
	}
	entries, _ := e.store.ListAuditFiltered(context.Background(), db.AuditFilter{ProjectID: pid, Limit: 50})
	var actions []string
	for _, en := range entries {
		actions = append(actions, en.Action)
	}
	got := strings.Join(actions, ",")
	for _, want := range []string{"system.yt_dlp.update", "project.transform_limits.update", "project.transforms.purge"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s not audited: %s", want, got)
		}
	}

	// Only the owner can install a binary.
	hash, _ := auth.HashPassword(testPassword)
	if err := e.store.CreateAdmin(context.Background(), &db.Admin{ID: db.NewID(db.PrefixAdmin), Email: "adm@example.com", PasswordHash: hash, Role: "admin", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	c := &client{e: e}
	c.csrf = c.do("POST", "/admin/api/auth/login", map[string]any{"email": "adm@example.com", "password": testPassword}, false).json(t)["csrf_token"].(string)
	expectProblem(t, c.do("POST", base+"/platform-imports/update-binary", nil, true), 403, "forbidden")
	if pp.updates != 1 {
		t.Fatal("a non-owner updated the binary")
	}
}
