package gokue_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zt4ff/gokue/v2"
)

type receiptEmail struct {
	to string
}

func (job receiptEmail) Process(context.Context) error {
	fmt.Println("Sending receipt to", job.to)
	return nil
}

func Example() {
	ctx := context.Background()
	queue, err := gokue.NewQueue(gokue.WithWorkerCount(1))
	if err != nil {
		panic(err)
	}

	if err := queue.Submit(ctx, receiptEmail{to: "customer@example.com"}); err != nil {
		panic(err)
	}
	// Close waits for accepted jobs to finish.
	if err := queue.Close(ctx); err != nil {
		panic(err)
	}

	// Output:
	// Sending receipt to customer@example.com
}

type exampleJobFunc func(context.Context) error

func (job exampleJobFunc) Process(ctx context.Context) error { return job(ctx) }

func ExampleQueue_Submit_retry() {
	ctx := context.Background()
	queue, err := gokue.NewQueue(
		gokue.WithMaxRetries(0),
		gokue.WithOnRetry(func(event gokue.JobEvent) {
			fmt.Printf("Attempt %d failed: %v\n", event.Attempt, event.Err)
		}),
	)
	if err != nil {
		panic(err)
	}

	unavailable := errors.New("billing service unavailable")
	attempts := 0
	syncInvoice := exampleJobFunc(func(context.Context) error {
		attempts++
		if attempts == 1 {
			return unavailable
		}
		fmt.Println("Invoice synced")
		return nil
	})
	// Allow one retry for this job, and only for a transient error.
	if err := queue.Submit(ctx, syncInvoice,
		gokue.MaxRetries(1),
		gokue.RetryDelay(0),
		gokue.RetryIf(func(err error) bool { return errors.Is(err, unavailable) }),
	); err != nil {
		panic(err)
	}
	if err := queue.Close(ctx); err != nil {
		panic(err)
	}

	stats := queue.Stats()
	fmt.Printf("Processed: %d, retried: %d\n", stats.Processed, stats.Retried)

	// Output:
	// Attempt 1 failed: billing service unavailable
	// Invoice synced
	// Processed: 1, retried: 1
}

func ExampleQueue_TrySubmit() {
	ctx := context.Background()
	queue, err := gokue.NewQueue(gokue.WithWorkerCount(1), gokue.WithQueueSize(1))
	if err != nil {
		panic(err)
	}

	started, release := make(chan struct{}), make(chan struct{})
	first := exampleJobFunc(func(ctx context.Context) error {
		close(started)
		<-release
		return (receiptEmail{to: "first@example.com"}).Process(ctx)
	})
	if err := queue.TrySubmit(ctx, first); err != nil {
		panic(err)
	}
	// Keep the only worker busy so the next receipt fills the waiting slot.
	<-started
	if err := queue.TrySubmit(ctx, receiptEmail{to: "second@example.com"}); err != nil {
		panic(err)
	}
	if err := queue.TrySubmit(ctx, receiptEmail{to: "third@example.com"}); errors.Is(err, gokue.ErrQueueFull) {
		fmt.Println("Queue full; try again later")
	} else if err != nil {
		panic(err)
	}

	close(release)
	if err := queue.Close(ctx); err != nil {
		panic(err)
	}

	// Output:
	// Queue full; try again later
	// Sending receipt to first@example.com
	// Sending receipt to second@example.com
}

type priceQuote struct{ sku string }

func (q priceQuote) Process(context.Context) (float64, error) {
	prices := map[string]float64{"book": 12.5, "pen": 1.25}
	return prices[q.sku], nil
}

func ExampleEnqueueTyped() {
	ctx := context.Background()
	queue, err := gokue.NewQueue()
	if err != nil {
		panic(err)
	}
	defer queue.Close(ctx)

	future, err := gokue.EnqueueTyped[float64](ctx, queue, priceQuote{sku: "book"})
	if err != nil {
		panic(err)
	}
	price, err := future.Wait(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println("book costs", price)

	// Output:
	// book costs 12.5
}

func ExampleQueue_EnqueueBatch() {
	ctx := context.Background()
	queue, err := gokue.NewQueue(gokue.WithWorkerCount(1), gokue.WithMaxRetries(0))
	if err != nil {
		panic(err)
	}
	defer queue.Close(ctx)

	group, err := queue.EnqueueBatch(ctx, []gokue.Job{
		receiptEmail{to: "a@example.com"},
		exampleJobFunc(func(context.Context) error { return errors.New("mailbox full") }),
	})
	if err != nil {
		panic(err)
	}
	// Wait returns once every job has finished, with the failures joined.
	fmt.Println("batch error:", group.Wait(ctx) != nil)

	// Output:
	// Sending receipt to a@example.com
	// batch error: true
}

func ExampleQueue_Cancel() {
	ctx := context.Background()
	queue, err := gokue.NewQueue()
	if err != nil {
		panic(err)
	}
	defer queue.Close(ctx)

	handle, err := queue.Enqueue(ctx, receiptEmail{to: "late@example.com"}, gokue.Delay(time.Hour))
	if err != nil {
		panic(err)
	}
	if err := queue.Cancel(ctx, handle.ID()); err != nil {
		panic(err)
	}
	fmt.Println(errors.Is(handle.Wait(ctx), gokue.ErrCancelled))

	// Output:
	// true
}

func ExampleQueue_Recur() {
	ctx := context.Background()
	queue, err := gokue.NewQueue()
	if err != nil {
		panic(err)
	}
	defer queue.Close(ctx)

	// Use gokue.ParseCron("*/5 * * * *") for cron expressions.
	schedule, err := gokue.Every(10 * time.Millisecond)
	if err != nil {
		panic(err)
	}
	ran := make(chan struct{}, 1)
	nightly, err := queue.Recur("cleanup", schedule, exampleJobFunc(func(context.Context) error {
		select {
		case ran <- struct{}{}:
		default:
		}
		return nil
	}))
	if err != nil {
		panic(err)
	}
	<-ran
	nightly.Stop()
	fmt.Println("cleanup ran")

	// Output:
	// cleanup ran
}
