package gokue

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
)

// ErrTypedPersistent is returned by EnqueueTyped and TryEnqueueTyped on a
// persistent queue: a result can only be handed back in the process that
// ran the job, which a store does not guarantee.
var ErrTypedPersistent = errors.New("typed jobs need an in-memory queue")

// TypedJob is a job that produces a result of type T.
type TypedJob[T any] interface {
	Process(ctx context.Context) (T, error)
}

// TypedFunc adapts a function to a TypedJob.
type TypedFunc[T any] func(ctx context.Context) (T, error)

// Process calls f.
func (f TypedFunc[T]) Process(ctx context.Context) (T, error) { return f(ctx) }

// Future follows a TypedJob accepted by EnqueueTyped or TryEnqueueTyped.
type Future[T any] struct {
	handle *Handle
	result *typedResult[T]
}

// ID is the job's ID.
func (f *Future[T]) ID() JobID { return f.handle.ID() }

// Handle returns the job's untyped Handle, for example to add it to a Group.
func (f *Future[T]) Handle() *Handle { return f.handle }

// Cancel cancels the job; see Queue.Cancel.
func (f *Future[T]) Cancel(ctx context.Context) error { return f.handle.Cancel(ctx) }

// Wait blocks until the job finishes or ctx is done and returns the value of
// its successful attempt. On any error, which Handle.Wait describes, it
// returns the zero value of T.
func (f *Future[T]) Wait(ctx context.Context) (T, error) {
	if err := f.handle.Wait(ctx); err != nil {
		var zero T
		return zero, err
	}
	return f.result.get(), nil
}

type typedResult[T any] struct {
	mu    sync.Mutex
	value T
}

func (r *typedResult[T]) set(v T) {
	r.mu.Lock()
	r.value = v
	r.mu.Unlock()
}

func (r *typedResult[T]) get() T {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.value
}

// typedJob runs a TypedJob as a Job and keeps its result. Its name is the
// wrapped job's, so stats, limits and hooks see the same name.
type typedJob[T any] struct {
	job    TypedJob[T]
	name   string
	result *typedResult[T]
}

func (j typedJob[T]) Name() string { return j.name }

func (j typedJob[T]) Process(ctx context.Context) error {
	v, err := j.job.Process(ctx)
	if err == nil {
		j.result.set(v)
	}
	return err
}

// EnqueueTyped submits job, blocking while the queue is full like Submit,
// and returns a Future for its result. All SubmitOptions apply. The job's
// name is its type name, or its Name method's value if it has one. It
// returns ErrTypedPersistent on a persistent queue.
func EnqueueTyped[T any](ctx context.Context, q *Queue, job TypedJob[T], opts ...SubmitOption) (*Future[T], error) {
	return enqueueTyped(ctx, q, job, false, opts)
}

// TryEnqueueTyped is EnqueueTyped that returns ErrQueueFull instead of
// blocking.
func TryEnqueueTyped[T any](ctx context.Context, q *Queue, job TypedJob[T], opts ...SubmitOption) (*Future[T], error) {
	return enqueueTyped(ctx, q, job, true, opts)
}

func enqueueTyped[T any](ctx context.Context, q *Queue, job TypedJob[T], try bool, opts []SubmitOption) (*Future[T], error) {
	if q == nil {
		return nil, ErrNilQueue
	}
	if job == nil {
		return nil, ErrNilJob
	}
	if q.dispatcher.Persistent() {
		return nil, ErrTypedPersistent
	}
	result := &typedResult[T]{}
	h, err := q.enqueue(ctx, typedJob[T]{job: job, name: typedName(job), result: result}, try, opts)
	if err != nil {
		return nil, err
	}
	return &Future[T]{handle: h, result: result}, nil
}

// typedName names a TypedJob the way jobpkg.NameOf names a Job.
func typedName(j any) string {
	if named, ok := j.(interface{ Name() string }); ok && named.Name() != "" {
		return named.Name()
	}
	typ := reflect.TypeOf(j)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if name := typ.Name(); name != "" {
		// Instantiated generic types are named like "TypedFunc[int]".
		if i := strings.IndexByte(name, '['); i > 0 {
			return name[:i]
		}
		return name
	}
	return "anonymous"
}
