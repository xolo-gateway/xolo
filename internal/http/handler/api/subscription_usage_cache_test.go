package api

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
)

// measuring answers one provider's gauges, complete unless failing, after
// waiting for release when it is set.
type measuring struct {
	failing   bool
	release   chan struct{}
	started   chan struct{}
	reads     atomic.Int32
	cancelled atomic.Bool
	once      sync.Once
}

func (m *measuring) Measure(ctx context.Context, _ model.OrgID, _ model.UserID) ([]service.PersonalProviderUsage, bool) {
	m.reads.Add(1)
	if m.started != nil {
		m.once.Do(func() { close(m.started) })
	}
	if m.release != nil {
		<-m.release
	}
	if ctx.Err() != nil {
		m.cancelled.Store(true)
	}
	return []service.PersonalProviderUsage{{Plan: model.SubscriptionPlan{Label: "Go"}}}, !m.failing
}

func newCache(m *measuring) *cachedSubscriptionUsage {
	return (&Handler{}).WithSubscriptionUsage(m).subscriptionUsage
}

func TestCachedSubscriptionUsage_DoesNotReuseAnIncompleteMeasurement(t *testing.T) {
	m := &measuring{failing: true}
	c := newCache(m)
	for range 3 {
		got, complete := c.Usage(context.Background(), "org-a", "user-1")
		if len(got) != 1 || complete {
			t.Fatalf("got %d providers, complete %v: want the figures read, told incomplete", len(got), complete)
		}
	}
	if n := m.reads.Load(); n != 3 {
		t.Fatalf("%d measurements, want one per request while a read fails", n)
	}
}

func TestCachedSubscriptionUsage_MeasuresBeyondTheRequestThatStartedIt(t *testing.T) {
	m := &measuring{release: make(chan struct{}), started: make(chan struct{})}
	c := newCache(m)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Usage(ctx, "org-a", "user-1")
		close(done)
	}()
	<-m.started
	cancel()
	close(m.release)
	<-done
	if m.cancelled.Load() {
		t.Fatal("the measurement saw the request's cancellation")
	}
	if _, complete := c.Usage(context.Background(), "org-a", "user-1"); !complete {
		t.Fatal("a reused measurement is complete")
	}
	if n := m.reads.Load(); n != 1 {
		t.Fatalf("%d measurements, want the first one reused", n)
	}
}

func TestCachedSubscriptionUsage_SharesAMeasurementBetweenTheRequestsWaitingForIt(t *testing.T) {
	m := &measuring{release: make(chan struct{}), started: make(chan struct{})}
	c := newCache(m)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); c.Usage(context.Background(), "org-a", "user-1") }()
	<-m.started
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); c.Usage(context.Background(), "org-a", "user-1") }()
	}
	// Let the waiting requests join the measurement under way.
	time.Sleep(50 * time.Millisecond)
	close(m.release)
	wg.Wait()
	if n := m.reads.Load(); n != 1 {
		t.Fatalf("%d measurements, want one for the requests that waited together", n)
	}
}

// hanging measures until its context ends, then answers its gauges as
// incomplete, as a measurement whose reads failed.
type hanging struct{ reads atomic.Int32 }

func (h *hanging) Measure(ctx context.Context, _ model.OrgID, _ model.UserID) ([]service.PersonalProviderUsage, bool) {
	h.reads.Add(1)
	<-ctx.Done()
	return nil, false
}

func TestCachedSubscriptionUsage_StopsAMeasurementThatHangs(t *testing.T) {
	h := &hanging{}
	c := (&Handler{}).WithSubscriptionUsage(h).subscriptionUsage
	c.timeout = 20 * time.Millisecond
	done := make(chan struct{})
	go func() {
		c.Usage(context.Background(), "org-a", "user-1")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the measurement is not bounded")
	}
	c.Usage(context.Background(), "org-a", "user-1")
	if n := h.reads.Load(); n != 2 {
		t.Fatalf("%d measurements, want the stopped one not reused", n)
	}
}
