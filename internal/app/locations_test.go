package app

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHeartbeatWaitCancellation(t *testing.T) {
	// A full admission queue must honor cancellation without touching the DB.
	ingest := locationIngest{slots: make(chan struct{}, 1)}
	ingest.slots <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := ingest.persist(ctx, &geoPoint{}, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if len(ingest.slots) != 1 {
		t.Fatal("cancelled waiter released another request's slot")
	}
}

func TestHeartbeatContention(t *testing.T) {
	f := newFleet(t, 0)
	id := f.add(.001, 2)
	token, err := f.Token(Actor{id, "rider"})
	f.must(err)

	// Without timestamps every accepted ping must advance the version.
	f.batch(50, func() { f.call(id, "/location", `{"lat":1,"lng":2}`, 200) })
	f.assert("heartbeat_version=51 FROM riders WHERE id=$1", id)

	// Concurrent timestamped pings can arrive in any order. Only newer ones
	// may commit, and the final point must agree with the newest timestamp.
	codes := make(chan int, 50)
	start := time.Now().Add(100 * time.Millisecond).UnixMilli()
	var group sync.WaitGroup
	for i := range 50 {
		group.Go(func() {
			body := fmt.Sprintf(`{"lat":%d,"lng":2,"timestamp":%d}`, i, start+int64(i))
			req := httptest.NewRequest("POST", "/api/riders/"+id+"/location", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			f.h.ServeHTTP(w, req)
			codes <- w.Code
		})
	}
	group.Wait()
	close(codes)
	commits := 0
	for code := range codes {
		switch code {
		case 200:
			commits++
		case 409:
		default:
			t.Fatalf("unexpected HTTP status %d", code)
		}
	}
	f.assert("heartbeat_version=$2 AND lat=49 AND client_at=$3 FROM riders WHERE id=$1", id, 51+commits, time.UnixMilli(start+49))
}
