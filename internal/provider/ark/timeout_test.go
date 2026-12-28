package ark

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tellyouwhat/backend/internal/contracts"
)

func TestMealPhotoUsesOnlyCallerDeadline(t *testing.T) {
	const photo = contracts.OperationMealPhotoCapture
	for _, frozen := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("frozen=%t/stream=%t", frozen, stream), func(t *testing.T) {
				req := validArkRequest()
				req.Operation = photo
				if frozen {
					req.ExecutionPolicy = &contracts.ExecutionPolicy{Version: "published", Endpoint: "saved", TimeoutSeconds: 180}
				}
				c := New(Config{BaseURL: "https://ark.test", APIKey: "fixture", Routes: map[contracts.Operation]Route{photo: {Model: "route", TimeoutSeconds: 90}}}, nil, nil)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				r, cancel, err := c.makeRequest(ctx, req, stream)
				if err != nil {
					t.Fatal(err)
				}
				defer cancel()
				defer r.Body.Close()
				if d, ok := r.Context().Deadline(); ok {
					t.Fatalf("unexpected provider deadline %v", d)
				}
				stop()
				if !errors.Is(r.Context().Err(), context.Canceled) {
					t.Fatal("caller cancellation lost")
				}
			})
		}
	}
}

func TestOtherOperationsKeepRouteTimeout(t *testing.T) {
	r := validArkRequest()
	c := New(Config{BaseURL: "https://ark.test", APIKey: "fixture", Routes: map[contracts.Operation]Route{r.Operation: {Model: "route", TimeoutSeconds: 5}}}, nil, nil)
	start := time.Now()
	h, cancel, err := c.makeRequest(t.Context(), r, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	defer h.Body.Close()
	d, ok := h.Context().Deadline()
	if !ok || d.Before(start.Add(5*time.Second)) || d.After(time.Now().Add(5*time.Second)) {
		t.Fatalf("unexpected deadline %v", d)
	}
}

type blockedProbe struct{}

func (blockedProbe) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-time.After(time.Minute):
		return nil, errors.New("probe was not bounded")
	}
}

func TestPhotoProtocolProbeStillTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New(Config{BaseURL: "https://ark.test", APIKey: "fixture"}, &http.Client{Transport: blockedProbe{}}, nil)
		start := time.Now()
		err := c.Probe(t.Context(), "fixture", contracts.OperationMealPhotoCapture, contracts.ExecutionPolicy{Version: "probe"})
		if err == nil || time.Since(start) != 25*time.Second {
			t.Fatalf("unexpected probe duration %v, err=%v", time.Since(start), err)
		}
	})
}
