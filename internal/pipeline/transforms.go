package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/db"
	"github.com/UdjinStolboviy/kadr-madia/internal/importer"
	"github.com/UdjinStolboviy/kadr-madia/internal/queue"
	"github.com/UdjinStolboviy/kadr-madia/internal/storage"
	"github.com/UdjinStolboviy/kadr-madia/internal/webhook"
)

// Limits of transient transforms (docs/adr/0020-transient-transforms.md).
const (
	TransformDefaultTTL   = time.Hour
	TransformMaxTTL       = 24 * time.Hour // default maximum ttl
	TransformKeepTTL      = 7 * 24 * time.Hour
	TransformMaxActive    = 8       // default: unfinished transforms per project
	TransformMaxBytes     = 2 << 30 // default: result bytes held per project
	TransformMinSignTTL   = time.Minute
	TransformMaxSignTTL   = time.Hour
	TransformDefaultSign  = 15 * time.Minute
	transformSweepBatch   = 100
	transformStartGrace   = 30 * time.Minute // headroom for queueing and processing before the TTL starts
	transformKeyPrefix    = "transient/"
	CodeTransformNotFound = "transform_not_found"
	CodeTransformNotReady = "transform_not_ready"
	CodeTransformLimit    = "transform_limit"
)

// TransformInput describes POST /v1/transforms.
type TransformInput struct {
	URL       string          `json:"url"`
	Preset    string          `json:"preset"`
	Mode      string          `json:"mode"`
	Kind      string          `json:"kind,omitempty"`
	Namespace string          `json:"namespace"`
	TTL       int             `json:"ttl,omitempty"` // seconds the result stays available after it is ready
	Keep      bool            `json:"keep,omitempty"`
	NoCache   bool            `json:"no_cache,omitempty"`
	Platform  bool            `json:"platform,omitempty"` // download the page with yt-dlp (see ImportURLInput)
	Metadata  json.RawMessage `json:"metadata,omitempty"`
}

// TransformFileView is one result file of a transform.
type TransformFileView struct {
	Name        string `json:"name"`
	Format      string `json:"format"`
	Bytes       int64  `json:"bytes"`
	ContentType string `json:"content_type"`
	URL         string `json:"url,omitempty"` // presigned GET (content endpoint only)
	ExpiresAt   string `json:"url_expires_at,omitempty"`
}

// TransformView is the API representation of a transform.
type TransformView struct {
	ID          string              `json:"id"`
	Status      string              `json:"status"`
	Kind        string              `json:"kind"`
	Namespace   string              `json:"namespace"`
	Cached      bool                `json:"cached,omitempty"`
	Keep        bool                `json:"keep"`
	SourceBytes int64               `json:"source_bytes,omitempty"`
	ResultBytes int64               `json:"result_bytes,omitempty"`
	DurationMs  int64               `json:"duration_ms,omitempty"`
	Files       []TransformFileView `json:"files,omitempty"`
	Analysis    json.RawMessage     `json:"analysis,omitempty"`
	Metadata    json.RawMessage     `json:"metadata,omitempty"`
	Source      json.RawMessage     `json:"source,omitempty"`
	Error       *TransformError     `json:"error,omitempty"`
	CreatedAt   string              `json:"created_at"`
	FinishedAt  *string             `json:"finished_at,omitempty"`
	ExpiresAt   string              `json:"expires_at"`
}

// TransformError is the failure of a transform.
type TransformError struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func transformView(t *db.Transform, cached bool) *TransformView {
	v := &TransformView{ID: t.ID, Status: t.Status, Kind: t.Kind, Namespace: t.NS, Cached: cached, Keep: t.Keep,
		SourceBytes: t.SourceBytes, ResultBytes: t.ResultBytes, DurationMs: t.DurationMs, Analysis: t.Analysis, Metadata: t.Metadata, Source: t.Source,
		CreatedAt: rfc3339(t.CreatedAt), FinishedAt: rfc3339p(t.FinishedAt), ExpiresAt: rfc3339(t.ExpiresAt)}
	for _, f := range t.Files {
		v.Files = append(v.Files, TransformFileView{Name: f.Name, Format: f.Format, Bytes: f.Bytes, ContentType: f.ContentType})
	}
	if t.ErrorCode != nil {
		v.Error = &TransformError{Code: *t.ErrorCode, Detail: deref(t.ErrorDetail)}
	}
	return v
}

type transformPayload struct {
	TransformID string `json:"transform_id"`
}

func transformPool(kind string, platform bool) string {
	if platform {
		return queue.PoolPlatform
	}
	return poolFor(kind)
}

func transformCacheKey(ns, url, presetID string, version int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d", ns, url, presetID, version)))
	return hex.EncodeToString(h[:])
}

// CreateTransform queues a transient transform: the URL is fetched, processed
// with the preset and the result is kept in the private bucket for ttl.
// A ready, unexpired transform of the same URL and preset version is returned
// instead of doing the work again (unless NoCache).
func (s *Service) CreateTransform(ctx context.Context, projectID string, in TransformInput) (*TransformView, error) {
	errs := map[string]string{}
	if in.Platform && in.Kind == "" && in.Preset == "" {
		in.Kind = platformDefaultKind(in.URL)
	}
	c, err := s.validateCommon(ctx, projectID, in.Preset, in.Mode, in.Kind, in.URL, in.Namespace, "private", "", in.Metadata, errs)
	if err != nil {
		return nil, err
	}
	if verr := s.fetcher.Validate(in.URL); verr != nil {
		errs["url"] = "must be an absolute http(s) URL without credentials, on a standard web port"
	}
	ref, src := strings.TrimSpace(in.URL), SourceDoc{Type: "url", URL: strings.TrimSpace(in.URL)}
	if in.Platform {
		if err := s.checkPlatformAllowed(ctx, projectID, in.URL, errs); err != nil {
			return nil, err
		}
		ref = platformPrefix + ref
		src = SourceDoc{Type: "platform", URL: src.URL, Platform: &PlatformSource{Site: importer.SiteID(in.URL), URL: src.URL}}
	}
	lim, err := s.effectiveTransformLimits(ctx, projectID)
	if err != nil {
		return nil, err
	}
	ttl := min(TransformDefaultTTL, lim.MaxTTL)
	if in.TTL != 0 {
		ttl = time.Duration(in.TTL) * time.Second
		if ttl < time.Minute || ttl > lim.MaxTTL {
			errs["ttl"] = fmt.Sprintf("must be between 60 and %d seconds", int(lim.MaxTTL/time.Second))
		}
	}
	if len(errs) > 0 {
		return nil, validationErr(errs)
	}
	// One cache entry per media: platform links are reduced to the site and
	// media id, so youtu.be, watch?v= and shorts links of a video share a result.
	cacheRef := ref
	if in.Platform {
		cacheRef = platformPrefix + importer.CanonicalPlatformURL(in.URL)
	}
	key := transformCacheKey(c.ns, cacheRef, c.preset.ID, c.preset.CurrentVersion)
	now := s.now()
	if !in.NoCache {
		if t, err := s.store.FindCachedTransform(ctx, projectID, key, now); err == nil {
			if in.Keep && !t.Keep {
				t.ExpiresAt = now.Add(TransformKeepTTL)
				if _, err := s.store.SetTransformExpiry(ctx, t.ID, t.ExpiresAt, true); err != nil {
					return nil, err
				}
				t.Keep = true
			}
			return transformView(t, true), nil
		} else if !errors.Is(err, db.ErrNotFound) {
			return nil, err
		}
	}
	t := &db.Transform{ID: db.NewID(db.PrefixTransform), ProjectID: projectID, NS: c.ns, Status: db.TransformQueued, SourceURL: ref, Source: sourceJSON(src),
		PresetID: c.preset.ID, PresetVersion: c.preset.CurrentVersion, Kind: c.kind, CacheKey: key, Keep: in.Keep, TTLSec: int64(ttl / time.Second),
		Metadata: c.metadata, CreatedAt: now, ExpiresAt: now.Add(ttl + transformStartGrace)}
	err = s.store.InTx(ctx, func(tx *db.Store) error {
		load, err := tx.TransformLoad(ctx, projectID)
		if err != nil {
			return err
		}
		if load.Active >= int64(lim.MaxActive) {
			return apiErr(http.StatusTooManyRequests, CodeTransformLimit, "at most %d transforms can run at once; try again shortly", lim.MaxActive)
		}
		if load.Bytes >= lim.MaxBytes {
			return apiErr(http.StatusTooManyRequests, CodeTransformLimit, "finished transforms hold %d bytes; delete some or wait for them to expire", load.Bytes)
		}
		if err := tx.CreateTransform(ctx, t); err != nil {
			return err
		}
		_, _, err = s.queue.Enqueue(ctx, tx, queue.EnqueueOptions{Kind: JobTransform, Pool: transformPool(c.kind, in.Platform), DedupeKey: "transform:" + t.ID,
			Payload: transformPayload{TransformID: t.ID}})
		return err
	})
	if err != nil {
		return nil, err
	}
	return transformView(t, false), nil
}

// GetTransform returns a transform of the project.
func (s *Service) GetTransform(ctx context.Context, projectID, id string) (*TransformView, error) {
	t, err := s.loadTransform(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	return transformView(t, false), nil
}

// ListTransforms lists the newest transforms of the project.
func (s *Service) ListTransforms(ctx context.Context, projectID, status string, limit int) ([]*TransformView, error) {
	ts, err := s.store.ListTransforms(ctx, projectID, status, limit)
	if err != nil {
		return nil, err
	}
	out := make([]*TransformView, 0, len(ts))
	for _, t := range ts {
		if allowed := allowedNamespaces(ctx); len(allowed) > 0 && !contains2(allowed, t.NS) {
			continue
		}
		out = append(out, transformView(t, false))
	}
	return out, nil
}

func contains2(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Service) loadTransform(ctx context.Context, projectID, id string) (*db.Transform, error) {
	t, err := s.store.GetTransform(ctx, id)
	if errors.Is(err, db.ErrNotFound) || (err == nil && t.ProjectID != projectID) {
		return nil, apiErr(http.StatusNotFound, CodeTransformNotFound, "transform %s not found", id)
	}
	if err != nil {
		return nil, err
	}
	if err := checkNamespace(ctx, t.NS); err != nil {
		return nil, apiErr(http.StatusNotFound, CodeTransformNotFound, "transform %s not found", id)
	}
	return t, nil
}

// TransformContent returns the result files with presigned GET URLs. The URLs
// point at the object store directly, never through Kadr (ADR 0020). ttl is
// the URL lifetime (default 15 minutes, at most 1 hour and the time left).
func (s *Service) TransformContent(ctx context.Context, projectID, id string, ttl time.Duration) (*TransformView, error) {
	t, err := s.loadTransform(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	switch t.Status {
	case db.TransformReady:
	case db.TransformExpired:
		return nil, apiErr(http.StatusGone, "transform_expired", "transform %s has expired and its files are deleted", id)
	default:
		return nil, apiErr(http.StatusConflict, CodeTransformNotReady, "transform %s is %s", id, t.Status)
	}
	now := s.now()
	left := t.ExpiresAt.Sub(now)
	if left <= 0 {
		return nil, apiErr(http.StatusGone, "transform_expired", "transform %s has expired and its files are deleted", id)
	}
	if ttl <= 0 {
		ttl = TransformDefaultSign
	}
	ttl = max(TransformMinSignTTL, min(ttl, TransformMaxSignTTL, left))
	if t.StorageProfileID == nil {
		return nil, fmt.Errorf("transform %s has no storage profile", t.ID)
	}
	tgt, err := s.storageByProfile(ctx, *t.StorageProfileID)
	if err != nil {
		return nil, err
	}
	v := transformView(t, false)
	for i, f := range t.Files {
		r, err := tgt.driver.PresignDownload(ctx, tgt.profile.PrivateBucket, f.Key, storage.PresignGetOptions{TTL: ttl, Now: now})
		if err != nil {
			return nil, apiErr(http.StatusBadGateway, CodeStorageError, "could not presign %s: %v", f.Name, err)
		}
		v.Files[i].URL, v.Files[i].ExpiresAt = r.URL, rfc3339(r.ExpiresAt)
	}
	return v, nil
}

// KeepTransform extends the life of a transform to the keep window (7 days).
func (s *Service) KeepTransform(ctx context.Context, projectID, id string) (*TransformView, error) {
	t, err := s.loadTransform(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	if t.Status == db.TransformExpired {
		return nil, apiErr(http.StatusGone, "transform_expired", "transform %s has expired and its files are deleted", id)
	}
	t.ExpiresAt, t.Keep = s.now().Add(TransformKeepTTL), true
	if _, err := s.store.SetTransformExpiry(ctx, t.ID, t.ExpiresAt, true); err != nil {
		return nil, err
	}
	return transformView(t, false), nil
}

// DeleteTransform deletes the result files right away.
func (s *Service) DeleteTransform(ctx context.Context, projectID, id string) error {
	t, err := s.loadTransform(ctx, projectID, id)
	if err != nil {
		return err
	}
	if t.Status == db.TransformExpired {
		return nil
	}
	return s.expireTransform(ctx, t)
}

// expireTransform deletes the objects of t, then marks it expired. A failed
// object delete keeps the row so the next sweep retries.
func (s *Service) expireTransform(ctx context.Context, t *db.Transform) error {
	// Mark first so an in-flight job that finishes later removes its own objects.
	if err := s.store.ExpireTransform(ctx, t.ID); err != nil {
		return err
	}
	if t.StorageProfileID == nil {
		return nil
	}
	tgt, err := s.storageByProfile(ctx, *t.StorageProfileID)
	if err != nil {
		return err
	}
	for _, f := range t.Files {
		if err := tgt.driver.Delete(ctx, tgt.profile.PrivateBucket, f.Key); err != nil {
			s.log.Warn("delete transform object", "transform_id", t.ID, "key", f.Key, "err", err)
			// The row is already expired; the R2 lifecycle rule on transient/ is the backstop.
		}
	}
	return nil
}

func (s *Service) runSweepTransforms(ctx context.Context, _ *queue.Job) error {
	n, err := s.SweepTransforms(ctx)
	if err != nil {
		s.log.Warn("transform sweep finished with errors", "err", err, "expired", n)
	}
	return nil
}

// SweepTransforms expires every transform whose time is up (one batch).
func (s *Service) SweepTransforms(ctx context.Context) (int, error) {
	ts, err := s.store.ListExpiredTransforms(ctx, s.now(), transformSweepBatch)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, t := range ts {
		if err := s.expireTransform(ctx, t); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// runTransform: fetch → process → upload to transient/ → record.
func (s *Service) runTransform(ctx context.Context, j *queue.Job) error {
	var p transformPayload
	if err := json.Unmarshal(j.Payload, &p); err != nil || p.TransformID == "" {
		return queue.Permanent(fmt.Errorf("bad payload %s", j.Payload))
	}
	t, err := s.store.GetTransform(ctx, p.TransformID)
	if err != nil {
		return queue.Permanent(fmt.Errorf("load transform %s: %w", p.TransformID, err))
	}
	if t.Status != db.TransformQueued && t.Status != db.TransformProcessing {
		return nil // deleted, expired or already settled
	}
	if _, err := s.store.StartTransform(ctx, t.ID); err != nil {
		return err
	}
	pc := &processCtx{job: j, upload: &db.Upload{ProjectID: t.ProjectID, NS: t.NS}}
	if pc.project, err = s.store.GetProject(ctx, t.ProjectID); err != nil {
		return err
	}
	pv, err := s.store.GetPresetVersion(ctx, t.PresetID, t.PresetVersion)
	if err != nil {
		return permanent(FailInternal, "preset version not found", err)
	}
	pc.kind = t.Kind
	switch pc.kind {
	case "video":
		err = json.Unmarshal(pv.Params, &pc.vparams)
	case "file":
		err = json.Unmarshal(pv.Params, &pc.fparams)
	case "audio":
		err = json.Unmarshal(pv.Params, &pc.aparams)
	default:
		pc.kind = "image"
		err = json.Unmarshal(pv.Params, &pc.params)
	}
	if err != nil {
		return permanent(FailInternal, "invalid preset parameters", err)
	}
	if pc.tgt, err = s.storageFor(ctx, pc.project); err != nil {
		return err
	}
	pc.workDir = filepath.Join(s.tmpDir, j.ID)
	if err := os.MkdirAll(pc.workDir, 0o750); err != nil {
		return fmt.Errorf("create work dir: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(pc.workDir); err != nil {
			s.log.Warn("remove work dir", "dir", pc.workDir, "err", err)
		}
	}()

	// Stream the source to a temporary file with a size limit; never into memory.
	srcPath := filepath.Join(pc.workDir, "source")
	f, err := os.OpenFile(srcPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	limit := pc.importLimit()
	var size int64
	if page, ok := strings.CutPrefix(t.SourceURL, platformPrefix); ok {
		f.Close()
		var path string
		path, size, _, err = s.fetchPlatform(ctx, t.ProjectID, pc.workDir, page, pc.platformLimits(), func(info *importer.PlatformInfo) {
			doc := SourceDoc{Type: "platform", URL: page, Platform: &PlatformSource{Site: info.Site, ID: info.ID, Title: info.Title,
				Uploader: info.Uploader, DurationS: info.DurationS, URL: page}}
			if err := s.store.SetTransformSource(ctx, t.ID, sourceJSON(doc)); err != nil {
				s.log.Warn("record platform source", "err", err)
			}
		})
		if err != nil {
			return err
		}
		srcPath = path
	} else {
		var gerr error
		size, _, _, gerr = s.fetcher.Get(ctx, t.SourceURL, limit, f)
		if cerr := f.Close(); gerr == nil {
			gerr = cerr
		}
		if gerr != nil {
			return classifyImportError(gerr, limit)
		}
	}
	if size == 0 {
		return permanent(FailImportFailed, "the remote file is empty", nil)
	}
	s.bytesIn.Add(int(size))
	outDir := filepath.Join(pc.workDir, "out")
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	var out *produced
	switch pc.kind {
	case "video":
		out, err = s.produceVideo(ctx, pc, srcPath, outDir)
	case "file":
		out, err = s.produceFile(ctx, pc, srcPath, outDir)
	case "audio":
		out, err = s.produceAudio(ctx, pc, srcPath, outDir)
	default:
		out, err = s.produceImage(ctx, pc, srcPath, outDir)
	}
	if err != nil {
		return err
	}

	prefix := transformKeyPrefix + pc.project.Slug + "/" + t.ID + "/"
	var uploaded []string
	cleanup := func() {
		for _, k := range uploaded {
			_ = pc.tgt.driver.Delete(context.WithoutCancel(ctx), pc.tgt.profile.PrivateBucket, k)
		}
	}
	var files []db.TransformFile
	var total int64
	for _, r := range out.files {
		key := prefix + renditionFile(r)
		ct := renditionContentType(r.format)
		if err := putFile(ctx, pc.tgt.driver, pc.tgt.profile.PrivateBucket, key, r.path, storage.PutOptions{
			ContentType: ct, CacheControl: CacheControlPrivate, ContentDisposition: r.disposition,
		}); err != nil {
			cleanup()
			return fmt.Errorf("upload result %s.%s: %w", r.name, r.format, err)
		}
		uploaded = append(uploaded, key)
		files = append(files, db.TransformFile{Name: r.name, Format: r.format, Key: key, Bytes: r.bytes, ContentType: ct})
		total += r.bytes
	}
	now := s.now()
	t.Files, t.SourceBytes, t.ResultBytes, t.DurationMs, t.Analysis = files, size, total, out.durationMs, out.audioJSON
	t.StorageProfileID = &pc.tgt.profile.ID
	ttl := time.Duration(t.TTLSec) * time.Second
	if t.Keep {
		ttl = TransformKeepTTL
	}
	t.ExpiresAt = now.Add(ttl)
	var settled bool
	err = s.store.InTx(ctx, func(tx *db.Store) error {
		ok, err := tx.FinishTransform(ctx, t, now)
		if err != nil || !ok {
			return err
		}
		settled = true
		if err := tx.AddUsageDaily(ctx, t.ProjectID, t.NS, now, db.UsageDelta{BytesIn: size, CPUMillis: out.cpuMillis,
			VideoSec: videoSecOf(pc.kind, out.durationMs), AudioSec: audioSecOf(pc.kind, out.durationMs)}); err != nil {
			return err
		}
		return s.emit(ctx, tx, t.ProjectID, webhook.EventTransformReady, map[string]any{"transform_id": t.ID, "namespace": t.NS,
			"kind": t.Kind, "result_bytes": total, "expires_at": rfc3339(t.ExpiresAt)})
	})
	if err != nil {
		cleanup()
		return err
	}
	if !settled { // deleted while it ran
		cleanup()
		return nil
	}
	s.notifier.publish(t.ID)
	return nil
}

// transformDead settles a transform whose job died.
func (s *Service) transformDead(ctx context.Context, j *queue.Job, cause error) {
	var p transformPayload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return
	}
	code, detail := FailInternal, "processing failed"
	var je *jobError
	if errors.As(cause, &je) {
		code, detail = je.code, je.detail
	}
	t, err := s.store.GetTransform(ctx, p.TransformID)
	if err != nil {
		return
	}
	err = s.store.InTx(ctx, func(tx *db.Store) error {
		ok, err := tx.FailTransform(ctx, t.ID, code, detail, s.now())
		if err != nil || !ok {
			return err
		}
		return s.emit(ctx, tx, t.ProjectID, webhook.EventTransformFailed, map[string]any{"transform_id": t.ID, "namespace": t.NS,
			"error": map[string]string{"code": code, "detail": detail}})
	})
	if err != nil {
		s.log.Error("mark transform failed", "transform_id", t.ID, "err", err)
		return
	}
	s.notifier.publish(t.ID)
}
