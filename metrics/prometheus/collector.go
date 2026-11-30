// Package prometheus exports gokue queue statistics as Prometheus metrics.
//
//	reg := prometheus.NewRegistry() // or prometheus.DefaultRegisterer
//	reg.MustRegister(gokueprom.New(q))
//	http.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
//
// The collector reads Queue.Stats and Queue.JobStats on every scrape, so it
// adds no work to job execution. Counters are labelled by job name; sum them
// for queue totals.
package prometheus

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/zt4ff/gokue/v2/stats"
)

// Source is the part of *gokue.Queue the collector reads.
type Source interface {
	Stats() stats.Snapshot
	JobStats() map[string]stats.JobSnapshot
}

// Option configures a Collector.
type Option func(*options)

type options struct {
	namespace string
	labels    prometheus.Labels
}

// WithNamespace sets the metric name prefix. The default is "gokue".
func WithNamespace(ns string) Option { return func(o *options) { o.namespace = ns } }

// WithConstLabels adds labels to every metric, for example
// prometheus.Labels{"queue": "emails"} when one process runs several queues.
func WithConstLabels(l prometheus.Labels) Option { return func(o *options) { o.labels = l } }

// Collector is a prometheus.Collector for one queue.
type Collector struct {
	src Source

	enqueued, processed, failed, retried, dropped, predicateFailed *prometheus.Desc
	durationTotal, durationMax                                     *prometheus.Desc
	depth, scheduled, running, idle                                *prometheus.Desc
}

var _ prometheus.Collector = (*Collector)(nil)

// New returns a collector for src, usually a *gokue.Queue.
func New(src Source, opts ...Option) *Collector {
	o := options{namespace: "gokue"}
	for _, opt := range opts {
		opt(&o)
	}
	job := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc(prometheus.BuildFQName(o.namespace, "", name), help, []string{"job"}, o.labels)
	}
	gauge := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc(prometheus.BuildFQName(o.namespace, "", name), help, nil, o.labels)
	}
	return &Collector{
		src:             src,
		enqueued:        job("jobs_enqueued_total", "Jobs accepted by Submit, TrySubmit or Run."),
		processed:       job("jobs_processed_total", "Jobs that finished successfully."),
		failed:          job("jobs_failed_total", "Jobs that failed after their last attempt."),
		retried:         job("jobs_retried_total", "Retry attempts scheduled."),
		dropped:         job("jobs_dropped_total", "Jobs rejected or abandoned without running to completion."),
		predicateFailed: job("jobs_retry_predicate_failed_total", "Failures not retried because the retry predicate returned false."),
		durationTotal:   job("job_duration_seconds_total", "Total time from first attempt to final outcome of finished jobs, including retry backoff."),
		durationMax:     job("job_duration_seconds_max", "Longest time from first attempt to final outcome of a finished job."),
		depth:           gauge("queue_depth", "Jobs waiting in the queue."),
		scheduled:       gauge("jobs_scheduled", "In-memory jobs waiting for their run time (delayed jobs and retry backoff)."),
		running:         gauge("jobs_running", "Jobs currently executing."),
		idle:            gauge("workers_idle", "Workers not currently running a job."),
	}
}

// Describe implements prometheus.Collector.
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{
		c.enqueued, c.processed, c.failed, c.retried, c.dropped, c.predicateFailed,
		c.durationTotal, c.durationMax, c.depth, c.scheduled, c.running, c.idle,
	} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	s := c.src.Stats()
	gauge := func(d *prometheus.Desc, v int) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, float64(v))
	}
	gauge(c.depth, s.QueueDepth)
	gauge(c.scheduled, s.Scheduled)
	gauge(c.running, s.Running)
	gauge(c.idle, s.IdleWorkers)

	for name, j := range c.src.JobStats() {
		counter := func(d *prometheus.Desc, v uint64) {
			ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v), name)
		}
		counter(c.enqueued, j.Enqueued)
		counter(c.processed, j.Processed)
		counter(c.failed, j.Failed)
		counter(c.retried, j.Retried)
		counter(c.dropped, j.Dropped)
		counter(c.predicateFailed, j.RetryPredicatesFailed)
		ch <- prometheus.MustNewConstMetric(c.durationTotal, prometheus.CounterValue, j.TotalDuration.Seconds(), name)
		ch <- prometheus.MustNewConstMetric(c.durationMax, prometheus.GaugeValue, j.MaxDuration.Seconds(), name)
	}
}
