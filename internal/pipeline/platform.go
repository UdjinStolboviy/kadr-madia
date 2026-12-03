package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/db"
	"github.com/UdjinStolboviy/kadr-madia/internal/importer"
)

// Error codes of platform imports.
const (
	CodePlatformDisabled     = "platform_disabled"
	CodePlatformNotInstalled = "platform_not_installed"
	CodePlatformDailyLimit   = "platform_daily_limit"

	platformPrefix = "platform:" // upload.source_ref / transform.source_url of platform sources
)

// PlatformAckVersion is the version of the warning text the owner must accept.
// Raising it requires a new confirmation (docs/M6-AUDIO-TRANSFORMS-PLAN.md §4.2).
const PlatformAckVersion = 1

// SourceDoc is the source of an asset or transform (assets.source_json).
type SourceDoc struct {
	Type     string          `json:"type"` // url | platform | cloud
	URL      string          `json:"url,omitempty"`
	Platform *PlatformSource `json:"platform,omitempty"`
}

// PlatformSource describes the page a platform import came from.
type PlatformSource struct {
	Site      string  `json:"site"`
	ID        string  `json:"id,omitempty"`
	Title     string  `json:"title,omitempty"`
	Uploader  string  `json:"uploader,omitempty"`
	DurationS float64 `json:"duration_sec,omitempty"`
	URL       string  `json:"url"`
}

func sourceJSON(d SourceDoc) json.RawMessage { b, _ := json.Marshal(d); return b }

// PlatformSettingsView is what the admin console shows about the opt-in.
type PlatformSettingsView struct {
	Installed    bool     `json:"installed"`
	Updatable    bool     `json:"updatable"` // the console can install a newer yt-dlp
	Version      string   `json:"version,omitempty"`
	Enabled      bool     `json:"enabled"`
	EnabledAt    *string  `json:"enabled_at,omitempty"`
	EnabledBy    *string  `json:"enabled_by,omitempty"`
	AckVersion   int      `json:"ack_version"`
	CurrentAck   int      `json:"current_ack_version"`
	Sites        []string `json:"sites"`
	AllSites     []string `json:"all_sites"`
	DailyLimit   int      `json:"daily_limit"`
	DownloadsDay int      `json:"downloads_today"`
}

// PlatformAvailable reports whether yt-dlp is installed on the host.
func (s *Service) PlatformAvailable() bool { return s.platform.Available() }

// PlatformSettings returns the opt-in state of a project.
func (s *Service) PlatformSettings(ctx context.Context, projectID string) (*PlatformSettingsView, error) {
	ps, err := s.store.GetPlatformSettings(ctx, projectID)
	if err != nil {
		return nil, err
	}
	n, err := s.store.PlatformDownloadsToday(ctx, projectID, s.now())
	if err != nil {
		return nil, err
	}
	v := &PlatformSettingsView{Installed: s.platform.Available(), Updatable: s.platform.CanUpdate(), Enabled: ps.Enabled(), EnabledAt: rfc3339p(ps.EnabledAt), EnabledBy: ps.EnabledBy,
		AckVersion: ps.AckVersion, CurrentAck: PlatformAckVersion, DailyLimit: ps.DailyLimit, DownloadsDay: n}
	for _, site := range importer.PlatformSites {
		v.AllSites = append(v.AllSites, site.ID)
	}
	v.Sites = v.AllSites
	if ps.Sites != nil {
		v.Sites = ps.Sites
	}
	if v.Installed {
		if ver, err := s.platform.Version(ctx); err == nil {
			v.Version = ver
		}
	}
	return v, nil
}

// EnablePlatformInput is the owner's confirmation.
type EnablePlatformInput struct {
	AckVersion int      `json:"ack_version"`
	AckTerms   bool     `json:"ack_terms"`  // "I understand the platforms' terms and the legal risks"
	AckRights  bool     `json:"ack_rights"` // "this project only downloads content I have the right to use"
	Slug       string   `json:"slug"`       // the project slug, typed
	Sites      []string `json:"sites,omitempty"`
}

// EnablePlatformImports validates the confirmation and turns the setting on.
// The caller (admin API) has already checked the role, the step-up
// authentication and that the caller is not an agent, and writes the audit entry.
func (s *Service) EnablePlatformImports(ctx context.Context, projectID, adminID, ip string, in EnablePlatformInput) error {
	p, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	errs := map[string]string{}
	if in.AckVersion != PlatformAckVersion {
		errs["ack_version"] = fmt.Sprintf("the warning text changed; confirm version %d", PlatformAckVersion)
	}
	if !in.AckTerms {
		errs["ack_terms"] = "must be confirmed"
	}
	if !in.AckRights {
		errs["ack_rights"] = "must be confirmed"
	}
	if strings.TrimSpace(in.Slug) != p.Slug {
		errs["slug"] = "type the project slug to confirm"
	}
	for _, id := range in.Sites {
		if _, ok := importer.SiteByID(id); !ok {
			errs["sites"] = "unknown site " + id
		}
	}
	if !s.platform.Available() {
		return apiErr(http.StatusConflict, CodePlatformNotInstalled, "yt-dlp is not installed on this host (see docs/OPERATIONS.md)")
	}
	if len(errs) > 0 {
		return validationErr(errs)
	}
	var sites []string
	if len(in.Sites) > 0 {
		sites = slices.Clone(in.Sites)
	}
	return s.store.EnablePlatformImports(ctx, projectID, adminID, ip, PlatformAckVersion, sites, s.now())
}

// DisablePlatformImports turns the setting off. Queued platform jobs then fail
// with platform_disabled; running ones finish.
func (s *Service) DisablePlatformImports(ctx context.Context, projectID string) error {
	return s.store.DisablePlatformImports(ctx, projectID, s.now())
}

// SetPlatformSites narrows the allowed sites and sets the daily limit.
func (s *Service) SetPlatformSites(ctx context.Context, projectID string, sites []string, dailyLimit int) error {
	for _, id := range sites {
		if _, ok := importer.SiteByID(id); !ok {
			return validationErr(map[string]string{"sites": "unknown site " + id})
		}
	}
	if dailyLimit < 0 || dailyLimit > 10000 {
		return validationErr(map[string]string{"daily_limit": "must be between 0 and 10000"})
	}
	if len(sites) == 0 {
		sites = nil
	}
	return s.store.SetPlatformSites(ctx, projectID, sites, dailyLimit, s.now())
}

// checkPlatformAllowed runs the request-time gate of a platform source.
func (s *Service) checkPlatformAllowed(ctx context.Context, projectID, rawURL string, errs map[string]string) error {
	if !s.platform.Available() {
		return apiErr(http.StatusConflict, CodePlatformNotInstalled, "platform downloads are not available on this server")
	}
	ps, err := s.store.GetPlatformSettings(ctx, projectID)
	if err != nil {
		return err
	}
	if !ps.Enabled() || ps.AckVersion != PlatformAckVersion {
		return apiErr(http.StatusForbidden, CodePlatformDisabled, "platform downloads are turned off for this project; a project owner can enable them in the admin console")
	}
	site := importer.SiteID(rawURL)
	if site == "" || (ps.Sites != nil && !slices.Contains(ps.Sites, site)) {
		errs["url"] = importer.CodePlatformUnsupportedSite + ": this link is not on the list of allowed sites"
		return nil
	}
	if until, _, err := s.store.PlatformBackoff(ctx, projectID, site); err != nil {
		return err
	} else if until.After(s.now()) {
		return apiErr(http.StatusTooManyRequests, importer.CodePlatformRateLimited, "%s is rate limiting this server; try again after %s", site, rfc3339(until))
	}
	if n, err := s.store.PlatformDownloadsToday(ctx, projectID, s.now()); err != nil {
		return err
	} else if n >= ps.DailyLimit {
		return apiErr(http.StatusTooManyRequests, CodePlatformDailyLimit, "the daily limit of %d platform downloads is reached", ps.DailyLimit)
	}
	return nil
}

type platformLimits struct {
	maxBytes int64
	maxSec   int64
	audio    bool
	maxW     int
}

func (pc *processCtx) platformLimits() platformLimits {
	l := platformLimits{maxBytes: pc.importLimit()}
	switch pc.kind {
	case "audio":
		l.audio, l.maxSec = true, int64(pc.aparams.Limits.MaxDurationSec)
	case "video":
		l.maxSec, l.maxW = int64(pc.vparams.Limits.MaxDurationSec), pc.vparams.Video.MaxWidth
	}
	return l
}

// fetchPlatform is the platform_fetch step: re-check the gate, probe, download
// through the per-job egress proxy, hash the file. It records the page facts on
// the asset or transform via record.
func (s *Service) fetchPlatform(ctx context.Context, projectID, workDir, pageURL string, lim platformLimits,
	record func(*importer.PlatformInfo)) (string, int64, []byte, error) {
	ps, err := s.store.GetPlatformSettings(ctx, projectID)
	if err != nil {
		return "", 0, nil, err
	}
	if !ps.Enabled() {
		return "", 0, nil, permanent(CodePlatformDisabled, "platform downloads were turned off before this job started", nil)
	}
	siteID := importer.SiteID(pageURL)
	site, ok := importer.SiteByID(siteID)
	if !ok || !s.platform.Available() {
		return "", 0, nil, permanent(importer.CodePlatformUnsupportedSite, "this link is not on the list of allowed sites", nil)
	}
	if until, _, err := s.store.PlatformBackoff(ctx, projectID, siteID); err != nil {
		return "", 0, nil, err
	} else if until.After(s.now()) {
		return "", 0, nil, permanent(importer.CodePlatformRateLimited, "the site is rate limiting this server; retry after "+rfc3339(until), nil)
	}
	if ok, err := s.store.ReservePlatformDownload(ctx, projectID, s.now(), ps.DailyLimit); err != nil {
		return "", 0, nil, err
	} else if !ok {
		return "", 0, nil, permanent(CodePlatformDailyLimit, fmt.Sprintf("the daily limit of %d platform downloads is reached", ps.DailyLimit), nil)
	}
	proxy, err := importer.StartEgressProxy(s.platformEgress.Clone())
	if err != nil {
		return "", 0, nil, err
	}
	defer proxy.Close()
	dir := filepath.Join(workDir, "platform")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", 0, nil, err
	}
	timeout := 10*time.Minute + time.Duration(lim.maxSec)*time.Second/2
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req := &importer.PlatformRequest{URL: pageURL, Site: site, ProxyURL: proxy.URL(), Dir: dir, MaxBytes: lim.maxBytes, MaxSec: lim.maxSec,
		Audio: lim.audio, MaxW: lim.maxW}
	info, err := s.platform.Probe(rctx, req)
	if err == nil {
		record(info)
		var path string
		if path, err = s.platform.Download(rctx, req); err == nil {
			f, oerr := os.Open(path)
			if oerr != nil {
				return "", 0, nil, oerr
			}
			defer f.Close()
			h := sha256.New()
			n, cerr := io.Copy(h, f)
			if cerr != nil {
				return "", 0, nil, cerr
			}
			if lim.maxBytes > 0 && n > lim.maxBytes {
				return "", 0, nil, permanent("too_large", fmt.Sprintf("the file is larger than the %d byte limit", lim.maxBytes), nil)
			}
			if err := s.store.ClearPlatformBackoff(ctx, projectID, siteID); err != nil {
				s.log.Warn("clear platform backoff", "err", err)
			}
			return path, n, h.Sum(nil), nil
		}
	}
	return "", 0, nil, s.classifyPlatformError(ctx, projectID, siteID, err)
}

func (s *Service) classifyPlatformError(ctx context.Context, projectID, site string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	pe, ok := importer.IsPlatformError(err)
	if !ok {
		if errors.Is(err, context.DeadlineExceeded) {
			return &jobError{code: importer.CodePlatformFailed, detail: "the platform download timed out", err: err}
		}
		return &jobError{code: importer.CodePlatformFailed, detail: "platform download failed", err: err}
	}
	if pe.Code == importer.CodePlatformRateLimited {
		until, rerr := s.store.RecordPlatformRateLimit(ctx, projectID, site, s.now())
		if rerr != nil {
			s.log.Warn("record platform backoff", "err", rerr)
		}
		return permanent(pe.Code, pe.Detail+" (paused until "+rfc3339(until)+")", err)
	}
	if pe.Permanent {
		return permanent(pe.Code, pe.Detail, err)
	}
	return &jobError{code: pe.Code, detail: pe.Detail, err: err}
}

// TakedownSource deletes every asset and transform of a project that came from
// a platform source (site, and optionally the platform's media id).
func (s *Service) TakedownSource(ctx context.Context, projectID string, m db.SourceMatch) (assets, transforms int, err error) {
	if _, ok := importer.SiteByID(m.Site); !ok {
		return 0, 0, validationErr(map[string]string{"site": "unknown site"})
	}
	aids, err := s.store.ListAssetIDsBySource(ctx, projectID, m)
	if err != nil {
		return 0, 0, err
	}
	for _, id := range aids {
		if err := s.DeleteAsset(ctx, projectID, id); err != nil {
			var pe *Error
			if errors.As(err, &pe) && pe.Status == http.StatusNotFound {
				continue
			}
			return assets, transforms, err
		}
		assets++
	}
	tids, err := s.store.ListTransformIDsBySource(ctx, projectID, m)
	if err != nil {
		return assets, 0, err
	}
	for _, id := range tids {
		if err := s.DeleteTransform(ctx, projectID, id); err != nil {
			return assets, transforms, err
		}
		transforms++
	}
	return assets, transforms, nil
}

// UpdatePlatformBinary installs the latest yt-dlp release (admin action).
func (s *Service) UpdatePlatformBinary(ctx context.Context) (*importer.UpdateResult, error) {
	if !s.platform.CanUpdate() {
		return nil, apiErr(http.StatusConflict, "platform_update_unavailable", "this server cannot update yt-dlp from the console; use `kadr yt-dlp update` on the host")
	}
	res, err := s.platform.Update(ctx)
	if err != nil {
		return nil, apiErr(http.StatusBadGateway, "platform_update_failed", "%v", err)
	}
	return res, nil
}
