package pipeline

import (
	"context"
	"fmt"
	"time"

	"github.com/UdjinStolboviy/kadr-madia/internal/db"
)

// Hard ceilings of the per-project transform limits: an owner can raise the
// defaults, but not past what one small host can hold.
const (
	TransformHardMaxActive = 64
	TransformHardMaxBytes  = 100 << 30
	TransformHardMaxTTL    = 7 * 24 * time.Hour
)

type effectiveLimits struct {
	MaxActive int
	MaxBytes  int64
	MaxTTL    time.Duration
}

func (s *Service) effectiveTransformLimits(ctx context.Context, projectID string) (effectiveLimits, error) {
	l, err := s.store.GetTransformLimits(ctx, projectID)
	if err != nil {
		return effectiveLimits{}, err
	}
	e := effectiveLimits{MaxActive: TransformMaxActive, MaxBytes: TransformMaxBytes, MaxTTL: TransformMaxTTL}
	if l.MaxActive > 0 {
		e.MaxActive = min(l.MaxActive, TransformHardMaxActive)
	}
	if l.MaxBytes > 0 {
		e.MaxBytes = min(l.MaxBytes, TransformHardMaxBytes)
	}
	if l.MaxTTLSec > 0 {
		e.MaxTTL = min(time.Duration(l.MaxTTLSec)*time.Second, TransformHardMaxTTL)
	}
	return e, nil
}

// TransformLimitsView is what the admin console shows and edits.
type TransformLimitsView struct {
	MaxActive int            `json:"max_active"`
	MaxBytes  int64          `json:"max_bytes"`
	MaxTTLSec int            `json:"max_ttl_sec"`
	Defaults  map[string]any `json:"defaults"`
	Hard      map[string]any `json:"hard"`
	Active    int            `json:"active"`
	Bytes     int64          `json:"bytes"`
	Counts    map[string]int `json:"counts"`
}

// TransformLimitsOf returns the limits in force and the current load.
func (s *Service) TransformLimitsOf(ctx context.Context, projectID string) (*TransformLimitsView, error) {
	e, err := s.effectiveTransformLimits(ctx, projectID)
	if err != nil {
		return nil, err
	}
	load, err := s.store.TransformLoad(ctx, projectID)
	if err != nil {
		return nil, err
	}
	counts, err := s.store.CountTransformsByStatus(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return &TransformLimitsView{MaxActive: e.MaxActive, MaxBytes: e.MaxBytes, MaxTTLSec: int(e.MaxTTL / time.Second),
		Defaults: map[string]any{"max_active": TransformMaxActive, "max_bytes": int64(TransformMaxBytes), "max_ttl_sec": int(TransformMaxTTL / time.Second)},
		Hard:     map[string]any{"max_active": TransformHardMaxActive, "max_bytes": int64(TransformHardMaxBytes), "max_ttl_sec": int(TransformHardMaxTTL / time.Second)},
		Active:   int(load.Active), Bytes: load.Bytes, Counts: counts}, nil
}

// SetTransformLimits validates and stores the limits; zeros restore a default.
func (s *Service) SetTransformLimits(ctx context.Context, projectID string, l db.TransformLimits) error {
	errs := map[string]string{}
	if l.MaxActive < 0 || l.MaxActive > TransformHardMaxActive {
		errs["max_active"] = fmt.Sprintf("must be between 1 and %d (0 = default)", TransformHardMaxActive)
	}
	if l.MaxBytes < 0 || l.MaxBytes > TransformHardMaxBytes || (l.MaxBytes > 0 && l.MaxBytes < 1<<20) {
		errs["max_bytes"] = fmt.Sprintf("must be between 1 MiB and %d bytes (0 = default)", int64(TransformHardMaxBytes))
	}
	if l.MaxTTLSec < 0 || l.MaxTTLSec > int(TransformHardMaxTTL/time.Second) || (l.MaxTTLSec > 0 && l.MaxTTLSec < 60) {
		errs["max_ttl_sec"] = fmt.Sprintf("must be between 60 and %d seconds (0 = default)", int(TransformHardMaxTTL/time.Second))
	}
	if len(errs) > 0 {
		return validationErr(errs)
	}
	return s.store.SetTransformLimits(ctx, projectID, l, s.now())
}

// PurgeTransforms deletes finished transforms of a project ahead of their expiry.
// scope is "failed", "ready" or "all" (every status that is not still running);
// olderThan keeps recent ones. It returns how many were removed.
func (s *Service) PurgeTransforms(ctx context.Context, projectID, scope string, olderThan time.Duration) (int, error) {
	var statuses []string
	switch scope {
	case "failed":
		statuses = []string{db.TransformFailed}
	case "ready":
		statuses = []string{db.TransformReady}
	case "all":
		statuses = []string{db.TransformFailed, db.TransformReady}
	default:
		return 0, validationErr(map[string]string{"scope": `must be "failed", "ready" or "all"`})
	}
	if olderThan < 0 {
		return 0, validationErr(map[string]string{"older_than_sec": "must not be negative"})
	}
	cutoff := s.now().Add(-olderThan)
	n := 0
	for _, st := range statuses {
		for {
			ts, err := s.store.ListTransforms(ctx, projectID, st, 200)
			if err != nil {
				return n, err
			}
			removed := 0
			for _, t := range ts {
				if t.CreatedAt.After(cutoff) {
					continue
				}
				if err := s.expireTransform(ctx, t); err != nil {
					return n, err
				}
				removed++
			}
			n += removed
			if removed == 0 || len(ts) < 200 {
				break
			}
		}
	}
	return n, nil
}

// WaitTransform returns the transform once it is ready or failed, or after wait
// (capped at MaxWait) with whatever state it is in.
func (s *Service) WaitTransform(ctx context.Context, projectID, id string, wait time.Duration) (*TransformView, error) {
	wait = min(max(wait, 0), MaxWait)
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		ch, unsubscribe := s.notifier.subscribe(id)
		t, err := s.loadTransform(ctx, projectID, id)
		if err != nil {
			unsubscribe()
			return nil, err
		}
		if wait == 0 || (t.Status != db.TransformQueued && t.Status != db.TransformProcessing) {
			unsubscribe()
			return transformView(t, false), nil
		}
		select {
		case <-ch:
			unsubscribe()
		case <-deadline.C:
			unsubscribe()
			wait = 0
		case <-ctx.Done():
			unsubscribe()
			return nil, ctx.Err()
		}
	}
}
