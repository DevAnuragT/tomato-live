package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func signatureOK(secret, header string, raw []byte, now int64) bool {
	ts, sig, ok := strings.Cut(header, ",")
	if !ok || secret == "" || !strings.HasPrefix(ts, "t=") || !strings.HasPrefix(sig, "v1=") {
		return false
	}
	stamp := ts[2:]
	unix, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || unix < now-300 || unix > now+300 || stamp != strconv.FormatInt(unix, 10) {
		return false
	}
	got, err := hex.DecodeString(sig[3:])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(raw)
	return hmac.Equal(got, mac.Sum(nil))
}

func (a *App) webhook(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 65536))
	if err != nil {
		reject(w, r, fail(400, "INVALID_BODY", "Unable to read payment body"))
		return
	}
	if len(r.Header.Values("X-Signature")) != 1 || !signatureOK(a.WebhookSecret, r.Header.Get("X-Signature"), raw, time.Now().Unix()) {
		reject(w, r, fail(401, "INVALID_SIGNATURE", "Invalid or stale payment signature"))
		return
	}
	var event struct {
		ID   string
		Type string
		Data struct {
			Order  string `json:"order_id"`
			Amount int64
		}
	}
	if json.Unmarshal(raw, &event) != nil || event.Type != "payment.succeeded" || strings.TrimSpace(event.ID) == "" || len(event.ID) > 256 || strings.ContainsRune(event.ID, 0) || !validID(event.Data.Order) || event.Data.Amount <= 0 {
		reject(w, r, fail(400, "INVALID_EVENT", "Invalid payment event"))
		return
	}
	ctx := r.Context()
	err = a.transaction(ctx, func(tx pgx.Tx) error {
		var total int64
		var state string
		if err := tx.QueryRow(ctx, "SELECT total,payment_status FROM orders WHERE id=$1 FOR UPDATE", event.Data.Order).Scan(&total, &state); err != nil {
			return err
		}
		if total != event.Data.Amount {
			return fail(409, "AMOUNT_MISMATCH", "Amount must equal order total")
		}
		replay := fail(409, "WEBHOOK_REPLAY", "Payment event or order already processed")
		if state != "PENDING" {
			return replay
		}
		tag, err := tx.Exec(ctx, "INSERT INTO payment_events(id,order_id,amount,body_hash) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING", event.ID, event.Data.Order, total, fmt.Sprintf("%x", sha256.Sum256(raw)))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return replay
		}
		_, err = tx.Exec(ctx, `UPDATE orders SET payment_status=CASE WHEN status='CANCELLED' THEN 'REFUND_PENDING' ELSE 'PAID' END,updated_at=clock_timestamp() WHERE id=$1`, event.Data.Order)
		return err
	})
	if err != nil {
		reject(w, r, err)
		return
	}
	send(w, 200, map[string]bool{"received": true})
}
