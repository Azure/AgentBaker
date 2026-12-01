package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type imagePullTimings struct {
	Config         time.Duration `json:"config"`
	CacheCheck     time.Duration `json:"cacheCheck"`
	Download       time.Duration `json:"download"`
	PullAndUnpack  time.Duration `json:"pullAndUnpack"`
	Unpack         time.Duration `json:"unpack"`
	UnpackObserved bool          `json:"unpackObserved"`
	Verification   time.Duration `json:"verification"`
	Total          time.Duration `json:"total"`
}

type imagePullTimingObserver struct {
	mu          sync.Mutex
	unpackStart time.Time
	unpackEnd   time.Time
	timings     imagePullTimings
}

func startImagePullTiming(ctx context.Context) (context.Context, *imagePullTimingObserver, func()) {
	observer := &imagePullTimingObserver{}
	// A context-local provider observes containerd's existing unpack spans without
	// changing Pull's fetch/unpack scheduling or exporting traces.
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(observer), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	ctx, span := provider.Tracer("image-fetcher").Start(ctx, "image-fetcher.pull-image")
	return ctx, observer, func() {
		span.End()
		if err := provider.Shutdown(context.Background()); err != nil {
			slog.Warn("image timing observer shutdown failed", "error", err)
		}
	}
}

func (o *imagePullTimingObserver) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (o *imagePullTimingObserver) OnEnd(span sdktrace.ReadOnlySpan) {
	if span.Name() == "pkg.unpack.unpacker.unpack" {
		o.observeUnpack(span.StartTime(), span.EndTime())
	}
}

func (o *imagePullTimingObserver) Shutdown(context.Context) error { return nil }

func (o *imagePullTimingObserver) ForceFlush(context.Context) error { return nil }

func (o *imagePullTimingObserver) observeUnpack(start, end time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.unpackStart.IsZero() || start.Before(o.unpackStart) {
		o.unpackStart = start
	}
	if end.After(o.unpackEnd) {
		o.unpackEnd = end
	}
}

func (o *imagePullTimingObserver) result(start time.Time) *imagePullTimings {
	o.mu.Lock()
	defer o.mu.Unlock()
	result := o.timings
	result.Total = time.Since(start)
	result.UnpackObserved = !o.unpackStart.IsZero()
	if result.UnpackObserved {
		result.Unpack = o.unpackEnd.Sub(o.unpackStart)
	}
	return &result
}
