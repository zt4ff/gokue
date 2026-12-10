package dispatcher

import (
	"container/heap"
	"math"
	"time"

	"github.com/zt4ff/gokue/v2/config"
	"github.com/zt4ff/gokue/v2/internal/logger"
)

// gauge is the live gauge counting a task held by the scheduler.
type gauge int8

const (
	gaugeNone gauge = iota
	gaugeScheduled
	gaugeQueued
)

// count moves t from the gauge it is counted in to g.
func (d *Dispatcher) count(t *Task, g gauge) {
	if t.gauge == g {
		return
	}
	switch t.gauge {
	case gaugeScheduled:
		d.scheduled.Add(-1)
	case gaugeQueued:
		d.queued.Add(-1)
	}
	switch g {
	case gaugeScheduled:
		d.scheduled.Add(1)
	case gaugeQueued:
		d.queued.Add(1)
	}
	t.gauge = g
}

// delayHeap orders delayed tasks by RunAt, then by submission.
type delayHeap []Task

func (h delayHeap) Len() int { return len(h) }
func (h delayHeap) Less(i, j int) bool {
	if !h[i].RunAt.Equal(h[j].RunAt) {
		return h[i].RunAt.Before(h[j].RunAt)
	}
	return h[i].seq < h[j].seq
}
func (h delayHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *delayHeap) Push(x any)   { *h = append(*h, x.(Task)) }
func (h *delayHeap) Pop() any     { return popLast((*[]Task)(h)) }

// readyHeap orders ready tasks by priority, highest first, then by
// submission. With priority aging, it orders them by rank instead: as all
// waiting tasks age at the same rate, comparing ranks equals comparing
// priority plus time waited, and the order never changes while they wait.
type readyHeap []Task

func (h readyHeap) Len() int { return len(h) }
func (h readyHeap) Less(i, j int) bool {
	if !h[i].rank.Equal(h[j].rank) {
		return h[i].rank.Before(h[j].rank)
	}
	if h[i].Priority != h[j].Priority {
		return h[i].Priority > h[j].Priority
	}
	return h[i].seq < h[j].seq
}
func (h readyHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *readyHeap) Push(x any)   { *h = append(*h, x.(Task)) }
func (h *readyHeap) Pop() any     { return popLast((*[]Task)(h)) }

func popLast(h *[]Task) Task {
	old := *h
	t := old[len(old)-1]
	old[len(old)-1] = Task{}
	*h = old[:len(old)-1]
	return t
}

// queues is the state owned by the scheduler goroutine.
type queues struct {
	delayed delayHeap
	ready   readyHeap
	// parked holds ready tasks held back by their job's limit, by name.
	parked map[string][]Task
}

// limit parks ready tasks whose limit does not allow another attempt now,
// returns parked tasks whose limit allows one again to the ready queue, and
// reports the earliest time a rate limit frees up (zero if none).
func (d *Dispatcher) limit(q *queues, now time.Time) time.Time {
	if d.limits == nil {
		return time.Time{}
	}
	var wake time.Time
	note := func(at time.Time) {
		if !at.IsZero() && (wake.IsZero() || at.Before(wake)) {
			wake = at
		}
	}
	for name, ts := range q.parked {
		if ok, at := d.limits.check(name, now, false); !ok {
			note(at)
			continue
		}
		for _, t := range ts {
			heap.Push(&q.ready, t)
		}
		delete(q.parked, name)
	}
	for len(q.ready) > 0 {
		name := q.ready[0].Name
		ok, at := d.limits.check(name, now, false)
		if ok {
			break
		}
		note(at)
		if q.parked == nil {
			q.parked = make(map[string][]Task)
		}
		q.parked[name] = append(q.parked[name], heap.Pop(&q.ready).(Task))
	}
	return wake
}

// accept files t as delayed or ready.
func (d *Dispatcher) accept(q *queues, t Task) {
	if t.ctl.isCancelled() {
		d.count(&t, gaugeNone)
		d.finishCancelled(t)
		return
	}
	if t.RunAt.After(time.Now()) {
		d.count(&t, gaugeScheduled)
		heap.Push(&q.delayed, t)
		return
	}
	d.count(&t, gaugeQueued)
	if d.aging > 0 {
		t.rank = agedRank(time.Now(), t.Priority, d.aging)
	}
	heap.Push(&q.ready, t)
}

// agedRank is now moved earlier by priority agings, saturating at the
// limits of time.Duration.
func agedRank(now time.Time, priority int, aging time.Duration) time.Time {
	limit := int64(math.MaxInt64/2) / int64(aging)
	steps := int64(priority)
	if steps > limit {
		steps = limit
	} else if steps < -limit {
		steps = -limit
	}
	return now.Add(-time.Duration(steps) * aging)
}

// promote moves delayed tasks whose RunAt has passed to the ready queue.
func (d *Dispatcher) promote(q *queues, now time.Time) {
	for len(q.delayed) > 0 && !q.delayed[0].RunAt.After(now) {
		d.accept(q, heap.Pop(&q.delayed).(Task))
	}
}

// scheduler holds accepted tasks: delayed tasks and retries until their RunAt
// has passed, then ready tasks until a worker is free. It always hands out
// the ready task with the highest priority. On quit it drops everything it
// still holds.
func (d *Dispatcher) scheduler() {
	defer d.wg.Done()
	var q queues
	for {
		now := time.Now()
		d.promote(&q, now)
		wakeAt := d.limit(&q, now)
		if len(q.delayed) > 0 && (wakeAt.IsZero() || q.delayed[0].RunAt.Before(wakeAt)) {
			wakeAt = q.delayed[0].RunAt
		}

		var out chan Task
		var next Task
		if len(q.ready) > 0 {
			out, next = d.due, q.ready[0]
			// Taken before the hand-off, so the worker cannot release it
			// first; refunded if the hand-off does not happen.
			d.limits.check(next.Name, now, true)
		}
		var wake <-chan time.Time
		var timer *time.Timer
		if !wakeAt.IsZero() {
			timer = time.NewTimer(time.Until(wakeAt))
			wake = timer.C
		}

		handed := false
		select {
		case t := <-d.schedule:
			d.accept(&q, t)
		case out <- next:
			handed = true
			t := heap.Pop(&q.ready).(Task)
			d.count(&t, gaugeNone)
		case id := <-d.cancels:
			d.dropCancelled(&q, id)
		case <-wake:
		case <-d.nudge:
		case <-d.quit:
			if timer != nil {
				timer.Stop()
			}
			if out != nil {
				d.limits.refund(next.Name)
			}
			d.dropAll(&q)
			return
		}
		if out != nil && !handed {
			d.limits.refund(next.Name)
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// dropAll abandons every task the scheduler holds.
func (d *Dispatcher) dropAll(q *queues) {
	held := [][]Task{q.delayed, q.ready}
	for _, ts := range q.parked {
		held = append(held, ts)
	}
	for _, h := range held {
		for _, t := range h {
			d.count(&t, gaugeNone)
			d.abandon(t)
		}
	}
	q.delayed, q.ready, q.parked = nil, nil, nil
}

// abandon gives up on a task during shutdown. A retry counts as failed, as
// its earlier attempt already ran; a job that never started counts as dropped.
func (d *Dispatcher) abandon(t Task) {
	d.releaseSlot(&t)
	if t.attempt == 0 {
		t.ctl.finish(ErrDropped)
		d.collector.RecordDropped(t.Name)
		logger.LogJobAbandoned(d.logger, t.Name, 0, logger.ReasonDispatcherShutdown, 0)
	} else {
		duration := time.Since(t.firstStart)
		d.collector.RecordFailed(t.Name, duration)
		logger.LogJobAbandoned(d.logger, t.Name, t.attempt, logger.ReasonDispatcherShutdown, duration)
		d.callHook(d.cfg.OnFailure, config.JobEvent{Name: t.Name, Attempt: t.attempt, Err: t.lastErr, Duration: duration})
		t.ctl.finish(t.lastErr)
	}
	d.work.Done()
}

// releaseSlot frees the queue slot t holds, if any.
func (d *Dispatcher) releaseSlot(t *Task) {
	if t.holdsSlot {
		<-d.slots
		t.holdsSlot = false
	}
}
