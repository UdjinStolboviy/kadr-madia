package admin

import (
	"net/http"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/api/httpx"
	"github.com/UdjinStolboviy/kadr-madia/internal/auth"
	"github.com/UdjinStolboviy/kadr-madia/internal/db"
	"github.com/UdjinStolboviy/kadr-madia/internal/pipeline"
)

// Platform imports (yt-dlp) are an owner opt-in (ADR 0021): enabling needs the
// owner role, a versioned two-checkbox confirmation with the typed project slug,
// the owner's password (and TOTP code when enabled) and writes an audit entry
// with the accepted text version, the admin and the IP. Agents can never reach
// these routes (access.PlatformManage is not grantable).

func (s *Server) handleGetPlatform(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	v, err := s.cfg.Pipeline.PlatformSettings(r.Context(), p.ID)
	if err != nil {
		s.pipelineError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

type enablePlatformRequest struct {
	pipeline.EnablePlatformInput
	Password string `json:"password"`
	TOTPCode string `json:"totp_code"`
}

func (s *Server) handleEnablePlatform(w http.ResponseWriter, r *http.Request) {
	var req enablePlatformRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		badJSON(w, err)
		return
	}
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	a := adminFrom(r.Context())
	if a == nil { // defence in depth: agents are already refused by the route's action
		httpx.WriteProblem(w, http.StatusForbidden, "forbidden", "only a signed-in owner can enable platform downloads")
		return
	}
	if !s.stepUp(w, r, a, req.Password, req.TOTPCode) {
		return
	}
	ip := httpx.ClientIP(r)
	err := s.cfg.Pipeline.EnablePlatformImports(r.Context(), p.ID, a.ID, ip, req.EnablePlatformInput)
	if err != nil {
		s.pipelineError(w, r, err)
		return
	}
	_ = s.audit(r, s.store, "project.platform_imports.enable", &p.ID, &p.ID,
		map[string]any{"ack_version": pipeline.PlatformAckVersion, "sites": req.Sites, "admin_id": a.ID})
	s.handleGetPlatform(w, r)
}

// stepUp re-checks the signed-in owner's password (and TOTP code) before a
// sensitive change. It writes the problem response and returns false on failure.
func (s *Server) stepUp(w http.ResponseWriter, r *http.Request, a *db.Admin, password, totpCode string) bool {
	ok, err := auth.VerifyPassword(a.PasswordHash, password)
	if err != nil {
		s.internalError(w, r, err)
		return false
	}
	if !ok {
		httpx.WriteProblem(w, http.StatusUnauthorized, "invalid_credentials", "enter your password to confirm")
		return false
	}
	if a.TOTPEnabled() {
		secret, err := s.cfg.Keyring.Decrypt(a.TOTPSecretEnc, totpAAD(a.ID))
		if err != nil {
			s.internalError(w, r, err)
			return false
		}
		if totpCode == "" {
			httpx.WriteProblem(w, http.StatusUnauthorized, "totp_required", "TOTP code required")
			return false
		}
		if !auth.ValidateTOTP(totpCode, string(secret), s.now()) {
			httpx.WriteProblem(w, http.StatusUnauthorized, "invalid_credentials", "invalid TOTP code")
			return false
		}
	}
	return true
}

func (s *Server) handleDisablePlatform(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	if err := s.cfg.Pipeline.DisablePlatformImports(r.Context(), p.ID); err != nil {
		s.pipelineError(w, r, err)
		return
	}
	_ = s.audit(r, s.store, "project.platform_imports.disable", &p.ID, &p.ID, nil)
	s.handleGetPlatform(w, r)
}

func (s *Server) handlePlatformSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sites      []string `json:"sites"`
		DailyLimit int      `json:"daily_limit"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		badJSON(w, err)
		return
	}
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	if err := s.cfg.Pipeline.SetPlatformSites(r.Context(), p.ID, req.Sites, req.DailyLimit); err != nil {
		s.pipelineError(w, r, err)
		return
	}
	_ = s.audit(r, s.store, "project.platform_imports.settings", &p.ID, &p.ID, map[string]any{"sites": req.Sites, "daily_limit": req.DailyLimit})
	s.handleGetPlatform(w, r)
}

// handlePlatformTakedown deletes every asset and transform of a platform source.
func (s *Server) handlePlatformTakedown(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Site string `json:"site"`
		ID   string `json:"id"` // platform media id; empty = every media of the site
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		badJSON(w, err)
		return
	}
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	assets, transforms, err := s.cfg.Pipeline.TakedownSource(r.Context(), p.ID, db.SourceMatch{Site: req.Site, ID: req.ID})
	if err != nil {
		s.pipelineError(w, r, err)
		return
	}
	_ = s.audit(r, s.store, "project.platform_imports.takedown", &p.ID, &p.ID,
		map[string]any{"site": req.Site, "id": req.ID, "assets": assets, "transforms": transforms})
	httpx.WriteJSON(w, http.StatusOK, map[string]int{"assets_deleted": assets, "transforms_deleted": transforms})
}

// handleUpdatePlatformBinary installs the latest yt-dlp release (owner only).
func (s *Server) handleUpdatePlatformBinary(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	res, err := s.cfg.Pipeline.UpdatePlatformBinary(r.Context())
	if err != nil {
		s.pipelineError(w, r, err)
		return
	}
	_ = s.audit(r, s.store, "system.yt_dlp.update", &p.ID, &p.ID, map[string]any{"old": res.Old, "new": res.New, "changed": res.Changed})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"old": res.Old, "new": res.New, "changed": res.Changed})
}

func (s *Server) handleGetTransformLimits(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	v, err := s.cfg.Pipeline.TransformLimitsOf(r.Context(), p.ID)
	if err != nil {
		s.pipelineError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, v)
}

func (s *Server) handleSetTransformLimits(w http.ResponseWriter, r *http.Request) {
	var req db.TransformLimits
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		badJSON(w, err)
		return
	}
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	if err := s.cfg.Pipeline.SetTransformLimits(r.Context(), p.ID, req); err != nil {
		s.pipelineError(w, r, err)
		return
	}
	_ = s.audit(r, s.store, "project.transform_limits.update", &p.ID, &p.ID, req)
	s.handleGetTransformLimits(w, r)
}

func (s *Server) handlePurgeTransforms(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope        string `json:"scope"`          // failed | ready | all
		OlderThanSec int    `json:"older_than_sec"` // keep newer ones
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		badJSON(w, err)
		return
	}
	p, ok := s.loadProject(w, r)
	if !ok || s.cfg.Pipeline == nil {
		return
	}
	n, err := s.cfg.Pipeline.PurgeTransforms(r.Context(), p.ID, req.Scope, time.Duration(req.OlderThanSec)*time.Second)
	if err != nil {
		s.pipelineError(w, r, err)
		return
	}
	_ = s.audit(r, s.store, "project.transforms.purge", &p.ID, &p.ID, map[string]any{"scope": req.Scope, "older_than_sec": req.OlderThanSec, "deleted": n})
	httpx.WriteJSON(w, http.StatusOK, map[string]int{"deleted": n})
}
