package layerbuild

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestStopSignalsWaitsForConsumer(t *testing.T) {
	r := &runner{
		ctx:        context.Background(),
		signalCh:   make(chan os.Signal, 1),
		signalStop: make(chan struct{}),
		signalDone: make(chan struct{}),
	}
	release := make(chan struct{})
	go func() {
		defer close(r.signalDone)
		<-r.signalCh
		<-release
		r.setPending(143)
	}()
	r.signalCh <- syscall.SIGTERM
	deadline := time.Now().Add(time.Second)
	for len(r.signalCh) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("consumer did not dequeue the signal")
		}
		time.Sleep(time.Millisecond)
	}
	stopped := make(chan struct{})
	go func() {
		r.stopSignals()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("stopSignals returned before the consumer published the pending status")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("stopSignals did not return after the consumer finished")
	}
	if got := r.pendingStatus(); got != 143 {
		t.Fatalf("pending status = %d, want 143", got)
	}
}

func TestStartSignalsDrainsBeforeStop(t *testing.T) {
	r := &runner{ctx: context.Background()}
	r.startSignals()
	r.signalCh <- syscall.SIGTERM
	r.stopSignals()
	if got := r.pendingStatus(); got != 143 {
		t.Fatalf("pending status = %d, want 143", got)
	}
}
