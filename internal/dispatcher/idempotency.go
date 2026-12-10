package dispatcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/zt4ff/gokue/v2/backend"
	"github.com/zt4ff/gokue/v2/internal/logger"
	"github.com/zt4ff/gokue/v2/job"
)

// ErrDuplicate is returned when a job with the same idempotency key was
// accepted within its TTL; the new job is not queued.
var ErrDuplicate = errors.New("duplicate idempotency key")

// keySweepInterval is the least time between sweeps of expired keys.
const keySweepInterval = time.Second

// keyEntry is one in-memory idempotency key.
type keyEntry struct {
	expires time.Time
	ctl     *Control
}

// keys holds the idempotency keys of an in-memory dispatcher.
type keys struct {
	mu        sync.Mutex
	m         map[string]*keyEntry
	lastSweep time.Time
}

// claim reserves key for ttl. It returns the entry to release if the task
// is then not accepted, or the existing entry if the key is still taken.
func (k *keys) claim(key string, ttl time.Duration, ctl *Control) (mine, existing *keyEntry) {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	if k.m == nil {
		k.m = make(map[string]*keyEntry)
	}
	if now.Sub(k.lastSweep) >= keySweepInterval {
		for name, e := range k.m {
			if !now.Before(e.expires) {
				delete(k.m, name)
			}
		}
		k.lastSweep = now
	}
	if e, ok := k.m[key]; ok && now.Before(e.expires) {
		return nil, e
	}
	e := &keyEntry{expires: now.Add(ttl), ctl: ctl}
	k.m[key] = e
	return e, nil
}

// release frees key if it is still held by e.
func (k *keys) release(key string, e *keyEntry) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m[key] == e {
		delete(k.m, key)
	}
}

// lookup returns the Control of the live entry for key, if any.
func (k *keys) lookup(key string) *Control {
	k.mu.Lock()
	defer k.mu.Unlock()
	if e, ok := k.m[key]; ok && time.Now().Before(e.expires) {
		return e.ctl
	}
	return nil
}

// KeyID is the record ID persistent dispatchers use for idempotency key,
// so that every process sharing a store derives the same one.
func KeyID(key string) job.ID {
	sum := sha256.Sum256([]byte(key))
	return job.ID("key-" + hex.EncodeToString(sum[:16]))
}

// saveKeyed saves rec, whose ID is derived from its idempotency key. A
// record left by an earlier job with the key is replaced once ttl has passed
// since it was created and it has finished; otherwise it returns
// ErrDuplicate.
func (d *Dispatcher) saveKeyed(ctx context.Context, rec backend.JobRecord, ttl time.Duration) error {
	err := d.store.Save(ctx, rec)
	if !errors.Is(err, backend.ErrAlreadyExists) {
		return err
	}
	old, err := d.store.Get(ctx, rec.ID)
	if errors.Is(err, backend.ErrNotFound) {
		return d.store.Save(ctx, rec)
	}
	if err != nil {
		return err
	}
	finished := old.Status != backend.StatusPending && old.Status != backend.StatusRunning
	if !finished || time.Since(old.CreatedAt) < ttl {
		return fmt.Errorf("%w: job %s", ErrDuplicate, rec.ID)
	}
	if err := d.store.Delete(ctx, rec.ID); err != nil && !errors.Is(err, backend.ErrNotFound) {
		return err
	}
	if err := d.store.Save(ctx, rec); errors.Is(err, backend.ErrAlreadyExists) {
		// Another process replaced it first.
		return fmt.Errorf("%w: job %s", ErrDuplicate, rec.ID)
	} else if err != nil {
		return err
	}
	return nil
}

// duplicateControl returns a Control following the job that holds key.
func (d *Dispatcher) duplicateControl(key string) *Control {
	if d.store == nil {
		return d.keys.lookup(key)
	}
	id := KeyID(key)
	ctl := newControl(d, id)
	if v, loaded := d.live.LoadOrStore(id, ctl); loaded {
		return v.(*Control)
	}
	return ctl
}

func (d *Dispatcher) rejectDuplicate(name string) error {
	logger.LogSubmitRejected(d.logger, name, logger.ReasonDuplicate)
	return ErrDuplicate
}
