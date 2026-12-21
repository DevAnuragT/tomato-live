package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRoutingBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/route/v1/driving/1.0000,2.0000;3.0000,4.0000" {
			w.Write([]byte(`{"code":"Ok","routes":[{"duration":123}]}`))
			return
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	t.Setenv("OSRM_URL", srv.URL)
	a := new(App)
	path := []stop{{"a", "dropoff", Point{4, 3}}}
	for range 2 {
		if s := a.estimate(t.Context(), Point{2, 1}, path, 25); s != 153 {
			t.Fatal(s)
		}
	}
	start := time.Now()
	for range 2 {
		if s := a.estimate(t.Context(), Point{4.001, 3}, path, 0); s <= 30 {
			t.Fatal(s)
		}
	}
	if time.Since(start) > 500*time.Millisecond || a.routing.calls != 2 || a.routing.hits != 1 || a.routing.fallbacks != 2 {
		t.Fatal("cache/timeout/breaker")
	}
}
