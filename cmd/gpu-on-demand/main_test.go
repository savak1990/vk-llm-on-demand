package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/config"
)

func TestCheckPrewarmConfig(t *testing.T) {
	on := config.Gateway{ProvisioningMode: "on-demand", OnDemand: config.OnDemand{PrewarmEnabled: true}}
	ok := config.Controller{IdleShutdownEnabled: true, IdleShutdownTimeout: 30 * time.Minute, PrewarmFirstIdleWindow: 10 * time.Minute}
	if err := checkPrewarmConfig(on, ok); err != nil {
		t.Fatalf("valid prewarm config: %v", err)
	}
	noIdle := ok
	noIdle.IdleShutdownEnabled = false
	if err := checkPrewarmConfig(on, noIdle); err == nil || !strings.Contains(err.Error(), "idle shutdown") {
		t.Fatalf("prewarm without idle shutdown: err = %v", err)
	}
	long := ok
	long.PrewarmFirstIdleWindow = 45 * time.Minute
	if err := checkPrewarmConfig(on, long); err == nil {
		t.Fatal("prewarm window above the idle timeout: want error")
	}
	for _, gw := range []config.Gateway{
		{ProvisioningMode: "on-demand"},
		{ProvisioningMode: "explicit", OnDemand: config.OnDemand{PrewarmEnabled: true}},
	} {
		if err := checkPrewarmConfig(gw, noIdle); err != nil {
			t.Fatalf("prewarm off (%q), idle off: %v", gw.ProvisioningMode, err)
		}
		if err := checkPrewarmConfig(gw, long); err != nil {
			t.Fatalf("prewarm off (%q), window above timeout: %v", gw.ProvisioningMode, err)
		}
	}
}

// TestWaitAndShutdownOnCancel drives the shutdown-coordination logic with fake
// shutdown funcs instead of real listeners, so it needs no sleep or network.
func TestWaitAndShutdownOnCancel(t *testing.T) {
	var aCalled, bCalled bool
	shutdownA := func(context.Context) error { aCalled = true; return nil }
	shutdownB := func(context.Context) error { bCalled = true; return nil }

	errs := make(chan error)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- waitAndShutdown(ctx, errs, shutdownA, shutdownB) }()

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitAndShutdown returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitAndShutdown did not return after cancel")
	}

	if !aCalled || !bCalled {
		t.Fatalf("expected both shutdown funcs called, got a=%v b=%v", aCalled, bCalled)
	}
}

// TestWaitAndShutdownReturnsListenError proves a listen error short-circuits
// the wait instead of requiring ctx cancellation.
func TestWaitAndShutdownReturnsListenError(t *testing.T) {
	wantErr := errors.New("listen failed")
	shutdownA := func(context.Context) error { return nil }
	shutdownB := func(context.Context) error { return nil }

	errs := make(chan error, 1)
	errs <- wantErr
	ctx := context.Background()

	done := make(chan error, 1)
	go func() { done <- waitAndShutdown(ctx, errs, shutdownA, shutdownB) }()

	select {
	case err := <-done:
		if !errors.Is(err, wantErr) {
			t.Fatalf("got error %v, want %v", err, wantErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitAndShutdown did not return on listen error")
	}
}

// TestWaitAndShutdownWaitsForInFlightWork proves waitAndShutdown waits for a
// blocked shutdown func (standing in for Shutdown draining a request) before
// returning, and that its context has a live deadline, not the cancelled parent.
func TestWaitAndShutdownWaitsForInFlightWork(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	shutdownA := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			t.Errorf("shutdown context already done at call time: %v", err)
		}
		close(started)
		<-release
		return nil
	}
	shutdownB := func(context.Context) error { return nil }

	errs := make(chan error)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- waitAndShutdown(ctx, errs, shutdownA, shutdownB) }()

	cancel()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdownA was never invoked")
	}

	// shutdownA is blocked on release, so wg.Wait() cannot finish yet: this is
	// a structural guarantee, not a scheduling race, since the code cannot
	// reach "return nil" while shutdownA has not returned.
	select {
	case <-done:
		t.Fatal("waitAndShutdown returned before in-flight shutdown finished")
	default:
	}

	close(release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitAndShutdown returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitAndShutdown did not return after release")
	}
}
