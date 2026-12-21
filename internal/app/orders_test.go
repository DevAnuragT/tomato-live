package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func signPayment(secret, raw string, ts int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", ts, raw)
	return fmt.Sprintf("t=%d,v1=%x", ts, mac.Sum(nil))
}

func TestSignature(t *testing.T) {
	now := time.Now().Unix()
	for _, ts := range []int64{now, now + 301, now - 301} {
		sig := signPayment("secret", "{}", ts)
		if signatureOK("secret", sig, []byte("{}"), now) != (ts == now) || signatureOK("secret", sig, []byte("{} "), now) || signatureOK("secret", sig+"zz", []byte("{}"), now) {
			t.Fatal(ts)
		}
	}
}

func TestOrderRaces(t *testing.T) {
	a := testApp(t)
	h := a.Handler()
	call := func(path, body, token, key, sig string) *httptest.ResponseRecorder {
		method := "POST"
		if body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, "/api/"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("X-Signature", sig)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	expect := func(w *httptest.ResponseRecorder, code int) string {
		t.Helper()
		if w.Code != code {
			t.Fatalf("expected %d, got %d %s", code, w.Code, w.Body)
		}
		return w.Body.String()
	}
	seed := `{"riders":1,"customers":2,"restaurants":2,"rider_capacity":2,"near":{"lat":19,"lng":72}}`
	a.Eval = false
	expect(call("eval/actors", seed, "", "", ""), 404)
	a.Eval = true
	expect(call("eval/actors", strings.Replace(seed, "19", "99", 1), "", "", ""), 400)
	var actors map[string][]seedActor
	if err := json.Unmarshal([]byte(expect(call("eval/actors", seed, "", "", ""), 200)), &actors); err != nil {
		t.Fatal(err)
	}
	if len(actors["riders"]) != 1 || actors["riders"][0].Capacity != 2 || len(actors["customers"]) != 2 || len(actors["restaurants"]) != 2 {
		t.Fatal("bad seed response")
	}
	customer := actors["customers"][0].Token
	restaurant := actors["restaurants"][0].Token
	body := fmt.Sprintf(`{"restaurant_id":"%s","total":199}`, actors["restaurants"][0].ID)
	expired, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, actorClaims{jwt.RegisteredClaims{Subject: uuid.NewString(), Issuer: "tomato-live", ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour))}, "customer"}).SignedString([]byte(a.JWTSecret))
	for _, bad := range []string{"", "broken", expired} {
		expect(call("orders", body, bad, "a", ""), 401)
	}
	expect(call("orders", body, restaurant, "a", ""), 403)
	expect(call("orders", body, customer, "", ""), 400)
	expect(call("orders", body+"{}", customer, "a", ""), 400)
	expect(call("orders", strings.Replace(body, "199", "0", 1), customer, "a", ""), 400)
	results := make(chan *httptest.ResponseRecorder, 100)
	for range 100 {
		go func() { results <- call("orders", body, customer, "a", "") }()
	}
	var id string
	created := 0
	for range 100 {
		w := <-results
		if w.Code == 201 {
			created++
		} else {
			expect(w, 200)
		}
		var o orderView
		if json.Unmarshal(w.Body.Bytes(), &o) != nil || o.Total != 199 || o.Status != "PLACED" || o.ID == "" || id != "" && id != o.ID {
			t.Fatal("inconsistent order")
		}
		id = o.ID
	}
	if created != 1 {
		t.Fatal(created)
	}
	expect(call("orders", strings.Replace(body, "199", "299", 1), customer, "a", ""), 409)
	same := strings.TrimSuffix(body, "}") + `,"delivery_location":{"lat":19,"lng":72}}`
	expect(call("orders", same, customer, "a", ""), 200)
	expect(call("orders", strings.Replace(same, `"lng":72`, `"lng":73`, 1), customer, "a", ""), 409)
	path := "orders/" + id
	expect(call(path, "", actors["customers"][1].Token, "", ""), 403)
	status := func(token, next string) *httptest.ResponseRecorder {
		return call(path+"/status", `{"status":"`+next+`"}`, token, "", "")
	}
	expect(status(restaurant, "ACCEPTED"), 409)
	expect(status(restaurant, "READY"), 409)
	expect(status(actors["restaurants"][1].Token, "ACCEPTED"), 403)
	raw := fmt.Sprintf(`{"id":"event1","type":"payment.succeeded","data":{"order_id":"%s","amount":199}}`, id)
	pay := func(raw string) *httptest.ResponseRecorder {
		return call("payments/webhook", raw, "", "", signPayment(a.WebhookSecret, raw, time.Now().Unix()))
	}
	expect(call("payments/webhook", raw, "", "", "bad"), 401)
	expect(pay(strings.Replace(raw, "199", "99", 1)), 409)
	expect(pay(strings.Replace(raw, id, uuid.NewString(), 1)), 404)
	for range 100 {
		go func() { results <- pay(raw) }()
	}
	paid := 0
	for range 100 {
		w := <-results
		if w.Code == 200 {
			paid++
		} else {
			expect(w, 409)
		}
	}
	if paid != 1 {
		t.Fatal(paid)
	}
	expect(pay(strings.Replace(raw, "event1", "event2", 1)), 409)
	if !strings.Contains(expect(call(path, "", customer, "", ""), 200), `"status":"PLACED"`) {
		t.Fatal("payment changed status")
	}
	expect(status(restaurant, "ACCEPTED"), 200)
	expect(status(restaurant, "ACCEPTED"), 200)
	expect(status(customer, "CANCELLED"), 403)
	expect(status(restaurant, "READY"), 200)
	expect(status(restaurant, "ACCEPTED"), 409)
	expect(status(restaurant, "READY"), 200)
	var count int
	if err := a.DB.QueryRow(t.Context(), "SELECT count(*) FROM jobs WHERE order_id=$1", id).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	expect(status(restaurant, "CANCELLED"), 200)
	expect(status(restaurant, "CANCELLED"), 200)
	expect(status(restaurant, "READY"), 409)
	if err := a.DB.QueryRow(t.Context(), "SELECT count(*) FROM jobs WHERE order_id=$1", id).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	var second orderView
	if err := json.Unmarshal([]byte(expect(call("orders", body, customer, "b", ""), 201)), &second); err != nil {
		t.Fatal(err)
	}
	path = "orders/" + second.ID
	go func() { results <- status(customer, "CANCELLED") }()
	go func() { results <- pay(strings.Replace(strings.Replace(raw, id, second.ID, 1), "event1", "event2", 1)) }()
	expect(<-results, 200)
	expect(<-results, 200)
	if !strings.Contains(expect(call(path, "", customer, "", ""), 200), "REFUND_PENDING") {
		t.Fatal("missing refund obligation")
	}
}
