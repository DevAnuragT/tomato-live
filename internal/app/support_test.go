package app

import "testing"

func TestSnapshotReason(t *testing.T) {
	rider := "00000000-0000-0000-0000-000000000001"
	cases := []struct {
		name string
		s    snapshot
		want string
	}{
		{"delivered", snapshot{Status: "DELIVERED", paid: true, timedOut: true}, "UNKNOWN"},
		{"cancelled", snapshot{Status: "CANCELLED", paid: true, timedOut: true}, "UNKNOWN"},
		{"unpaid", snapshot{Status: "PLACED", paid: false}, "PAYMENT_PENDING"},
		{"stale rider", snapshot{Status: "PICKED_UP", paid: true, Rider: &rider, Stale: true, timedOut: true}, "RIDER_OFFLINE"},
		{"timeout while reoffered", snapshot{Status: "READY", paid: true, timedOut: true, pending: true}, "OFFER_TIMEOUT"},
		{"timeout before reoffer", snapshot{Status: "READY", paid: true, timedOut: true, pending: false}, "OFFER_TIMEOUT"},
		{"waiting with pending offer", snapshot{Status: "READY", paid: true, waiting: true, pending: true}, "UNKNOWN"},
		{"no available rider", snapshot{Status: "READY", paid: true, waiting: true, pending: false}, "NO_AVAILABLE_RIDER"},
		{"restaurant delay", snapshot{Status: "READY", paid: true, Rider: &rider, overdue: true, latePrep: true}, "RESTAURANT_DELAY"},
		{"delivery delay", snapshot{Status: "PICKED_UP", paid: true, Rider: &rider, overdue: true, lateDelivery: true}, "DELIVERY_DELAY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.s.reason(); got != tc.want {
				t.Fatalf("reason() = %q, want %q", got, tc.want)
			}
		})
	}
}
