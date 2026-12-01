package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/containerd/containerd/v2/pkg/tracing"
	"go.opentelemetry.io/otel"
)

func TestPullTimingUsesIsolatedContainerdSpans(t *testing.T) {
	global := otel.GetTracerProvider()
	start := time.Now()
	ctx, observer, finish := startImagePullTiming(context.Background())
	_, other, finishOther := startImagePullTiming(context.Background())
	_, unrelated := tracing.StartSpan(ctx, "pkg.unpack.unpacker.UnpackHandler")
	unrelated.End()
	if observer.result(start).UnpackObserved {
		t.Fatal("descriptor dispatch was mislabeled as unpack")
	}
	_, unpack := tracing.StartSpan(ctx, "pkg.unpack.unpacker.unpack")
	unpack.End()
	finish()
	finishOther()
	timings := observer.result(start)
	if !timings.UnpackObserved || timings.Unpack <= 0 || timings.Unpack > timings.Total {
		t.Fatalf("native unpack span was not captured: %+v", timings)
	}
	if other.result(start).UnpackObserved || otel.GetTracerProvider() != global {
		t.Fatal("timing collection escaped the per-image context")
	}
}

func TestPullTimingDoesNotSumOverlappingUnpacks(t *testing.T) {
	observer := &imagePullTimingObserver{}
	start := time.Now().Add(-4 * time.Second)
	observer.observeUnpack(start, start.Add(3*time.Second))
	observer.observeUnpack(start.Add(time.Second), start.Add(4*time.Second))
	if got := observer.result(start).Unpack; got != 4*time.Second {
		t.Fatalf("unpack elapsed window = %v, want 4s", got)
	}
}

func TestPullTimingPreservesEarlyFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "containerd"), []byte("#!/bin/sh\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	result, err := pullAndUnpackImage(context.Background(), nil, "test/image:tag")
	if err == nil || result.Outcome != "failed" || result.Reference != "test/image:tag" {
		t.Fatalf("configuration failure was not preserved: result=%+v err=%v", result, err)
	}
	timings := result.Timings
	if timings == nil || timings.Config <= 0 || timings.Download != 0 ||
		timings.UnpackObserved || timings.Verification != 0 || timings.Total < timings.Config {
		t.Fatalf("early failure phases are misleading: %+v", timings)
	}
}
