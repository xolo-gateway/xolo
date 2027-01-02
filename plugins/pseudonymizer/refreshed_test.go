package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// A load holds the requests of its own value only.
func TestRefreshed_LoadHoldsNoOtherRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRefreshed[string, string](3, time.Hour)
		release := make(chan struct{})
		load := func(context.Context, string) (string, time.Duration, error) { return "ready", time.Hour, nil }
		slow := func(context.Context, string) (string, time.Duration, error) {
			<-release
			return "slow", time.Hour, nil
		}
		if _, err := r.get(t.Context(), "fr", load); err != nil {
			t.Fatal(err)
		}
		done := make(chan string)
		go func() {
			value, _ := r.get(t.Context(), "en", slow)
			done <- value
		}()
		synctest.Wait()
		if value, err := r.get(t.Context(), "fr", load); err != nil || value != "ready" {
			t.Errorf("got %q, %v", value, err)
		}
		close(release)
		if value := <-done; value != "slow" {
			t.Errorf("the request that waited got %q", value)
		}
	})
}

// A request that gives up does not stop the load: the next one finds it done.
func TestRefreshed_LoadOutlivesItsRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRefreshed[string, string](3, time.Hour)
		var loads atomic.Int32
		load := func(ctx context.Context, _ string) (string, time.Duration, error) {
			loads.Add(1)
			select {
			case <-time.After(time.Minute):
				return "ready", time.Hour, nil
			case <-ctx.Done():
				return "", 0, ctx.Err()
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := r.get(ctx, "fr", load); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want the end of the request", err)
		}
		if _, err := r.get(t.Context(), "fr", load); err != nil {
			t.Fatal(err)
		}
		if n := loads.Load(); n != 1 {
			t.Errorf("%d loads, want 1", n)
		}
	})
}

// A failed first load is tried again by the next request.
func TestRefreshed_FailedFirstLoadIsTriedAgain(t *testing.T) {
	r := newRefreshed[string, string](3, time.Hour)
	failure := errors.New("unreachable")
	if _, err := r.get(t.Context(), "fr", func(context.Context, string) (string, time.Duration, error) { return "", 0, failure }); !errors.Is(err, failure) {
		t.Fatalf("error = %v, want %v", err, failure)
	}
	if _, err := r.get(t.Context(), "fr", func(context.Context, string) (string, time.Duration, error) { return "ready", time.Hour, nil }); err != nil {
		t.Errorf("second request: %v", err)
	}
}

// The value in use serves the requests while it is refreshed, and when that
// fails.
func TestRefreshed_ServesWhileRefreshing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRefreshed[string, int32](3, time.Hour)
		var loads atomic.Int32
		load := func(_ context.Context, current int32) (int32, time.Duration, error) {
			n := loads.Add(1)
			if n > 1 && current != 1 {
				t.Errorf("load %d was given %d as the value in use, want 1", n, current)
			}
			if n == 2 {
				return 0, 0, errors.New("unreachable")
			}
			return n, 6 * time.Hour, nil
		}
		expect := func(value, count int32) {
			t.Helper()
			got, err := r.get(t.Context(), "fr", load)
			synctest.Wait()
			if err != nil || got != value || loads.Load() != count {
				t.Errorf("got %d (err %v) after %d loads, want %d after %d", got, err, loads.Load(), value, count)
			}
		}
		expect(1, 1)
		expect(1, 1)
		time.Sleep(6 * time.Hour)
		expect(1, 2) // fails
		expect(1, 2) // not tried on every request
		time.Sleep(refreshFailureDelay)
		expect(1, 3)
		expect(3, 3)
	})
}

// The values kept are bounded, whatever the keys.
func TestRefreshed_Bounded(t *testing.T) {
	r := newRefreshed[int, int](3, time.Hour)
	for key := range 5 {
		if _, err := r.get(t.Context(), key, func(context.Context, int) (int, time.Duration, error) { return key, time.Hour, nil }); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.values.Len(); n != 3 {
		t.Errorf("%d values kept, want 3", n)
	}
}
