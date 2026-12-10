package gokue

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Group collects the handles of related jobs so they can be waited for or
// cancelled together. Its methods are safe for concurrent use.
type Group struct {
	q       *Queue
	mu      sync.Mutex
	handles []*Handle
}

// NewGroup returns an empty Group that submits to q.
func (q *Queue) NewGroup() *Group { return &Group{q: q} }

// Enqueue submits job to the group's queue like Queue.Enqueue and adds it
// to the group.
func (g *Group) Enqueue(ctx context.Context, job Job, opts ...SubmitOption) (*Handle, error) {
	h, err := g.q.Enqueue(ctx, job, opts...)
	if err != nil {
		return nil, err
	}
	g.Add(h)
	return h, nil
}

// TryEnqueue is Enqueue that returns ErrQueueFull instead of blocking.
func (g *Group) TryEnqueue(ctx context.Context, job Job, opts ...SubmitOption) (*Handle, error) {
	h, err := g.q.TryEnqueue(ctx, job, opts...)
	if err != nil {
		return nil, err
	}
	g.Add(h)
	return h, nil
}

// Add adds handles, for example Future.Handle(), to the group.
func (g *Group) Add(handles ...*Handle) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, h := range handles {
		if h != nil {
			g.handles = append(g.handles, h)
		}
	}
}

// Handles returns the group's handles in the order they were added.
func (g *Group) Handles() []*Handle {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]*Handle(nil), g.handles...)
}

// Len is the number of jobs in the group.
func (g *Group) Len() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.handles)
}

// Wait blocks until every job in the group has finished, or ctx is done.
// It returns nil if all succeeded, ctx.Err() if ctx ended first, and
// otherwise the errors of the failed jobs joined with errors.Join, each
// prefixed by its job ID, so errors.Is(err, ErrCancelled) and similar
// checks work.
func (g *Group) Wait(ctx context.Context) error {
	var errs []error
	for _, h := range g.Handles() {
		err := h.Wait(ctx)
		if err == nil {
			continue
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		errs = append(errs, fmt.Errorf("job %s: %w", h.ID(), err))
	}
	return errors.Join(errs...)
}

// Cancel cancels every unfinished job in the group. Jobs that already
// finished are skipped; other errors are joined.
func (g *Group) Cancel(ctx context.Context) error {
	var errs []error
	for _, h := range g.Handles() {
		if err := h.Cancel(ctx); err != nil && !errors.Is(err, ErrJobNotFound) {
			errs = append(errs, fmt.Errorf("job %s: %w", h.ID(), err))
		}
	}
	return errors.Join(errs...)
}

// EnqueueBatch submits jobs in order, like Enqueue, with opts applied to
// each, and returns them as a Group. It stops at the first job that is not
// accepted and returns the group of the jobs accepted so far together with
// that error, which names the job's index. Accepted jobs keep running; call
// Cancel on the group to withdraw them.
func (q *Queue) EnqueueBatch(ctx context.Context, jobs []Job, opts ...SubmitOption) (*Group, error) {
	if q == nil {
		return nil, ErrNilQueue
	}
	g := q.NewGroup()
	for i, job := range jobs {
		if _, err := g.Enqueue(ctx, job, opts...); err != nil {
			return g, fmt.Errorf("gokue: batch job %d: %w", i, err)
		}
	}
	return g, nil
}
