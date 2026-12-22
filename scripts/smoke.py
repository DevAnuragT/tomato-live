"""Public-contract verification for an isolated evaluation instance (writes one order)."""
import argparse
import hmac
import json
import os
import time
import urllib.error
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def check(ok, message):
    if not ok:
        raise SystemExit(message)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default="http://localhost:8080")
    parser.add_argument("--require-model", action="store_true")
    parser.add_argument("--verify-expiry", action="store_true",
                        help="Let the nearest offer expire, then use the second rider")
    parser.add_argument("--lat", type=float, default=18.512)
    args = parser.parse_args()
    base = args.base_url.rstrip("/")
    opener = urllib.request.build_opener(NoRedirect)
    secret = os.environ["PAYMENT_WEBHOOK_SECRET"].encode()

    def request(path, actor=None, body=None, codes=(200,), headers=None, stream=False):
        head = dict(headers or {})
        if actor:
            head["Authorization"] = "Bearer " + actor["token"]
        if body is not None:
            head["Content-Type"] = "application/json"
            if not isinstance(body, bytes):
                body = json.dumps(body).encode()
        req = urllib.request.Request(base + path, data=body, headers=head)
        try:
            response = opener.open(req, timeout=10)
        except urllib.error.HTTPError as e:
            response = e
        check(response.status in codes, f"{path} returned {response.status}, expected {codes}")
        if stream:
            return response
        with response:
            value = json.load(response)
            if response.status >= 400:
                check({"code", "message", "request_id"} <= value["error"].keys(), "error format")
            return value

    check(request("/readyz")["ready"], "not ready")
    with request("/docs", stream=True) as page:
        check(b"openapi.json" in page.read(), "OpenAPI link missing")
    spec = request("/openapi.json")
    required = {"orders", "orders/{id}/status", "orders/{id}", "orders/{id}/track",
                "riders/{id}/location", "riders/{id}/offers", "riders/{id}/offers/{offerId}/accept",
                "support/ask", "eval/actors", "payments/webhook"}
    check({"/api/" + path for path in required} <= spec["paths"].keys(), "OpenAPI paths")
    check(spec["components"]["securitySchemes"], "OpenAPI authentication missing")
    near = {"lat": args.lat, "lng": 73.85}
    actors = request("/api/eval/actors", body={
        "customers": 2, "riders": 2, "restaurants": 1, "rider_capacity": 2, "near": near,
    })
    check(set(actors) == {"riders", "customers", "restaurants"}, "actor envelope")
    for role, group in actors.items():
        fields = {"id", "token", "capacity"} if role == "riders" else {"id", "token"}
        check(all(set(actor) == fields for actor in group), "actor shape")
    customer, stranger = actors["customers"]
    rider, far = actors["riders"]
    restaurant, = actors["restaurants"]
    check(rider["capacity"] == far["capacity"] == 2, "wrong capacity")
    rider_path = "/api/riders/" + rider["id"]
    far_path = "/api/riders/" + far["id"]
    request(rider_path + "/location", rider, near)
    request(far_path + "/location", far, dict(near, lng=73.86))
    order = {"restaurant_id": restaurant["id"], "total": 4321,
             "delivery_location": dict(near, lng=73.854)}
    key = {"Idempotency-Key": customer["id"]}
    created = request("/api/orders", customer, order, (201,), key)
    oid = created["id"]
    path = "/api/orders/" + oid
    check(created["total"] == 4321 and created["status"] == "PLACED", "creation")
    check(request("/api/orders", customer, order, headers=key)["id"] == oid, "idempotency")
    request("/api/orders", customer, dict(order, total=22), (409,), key)
    request(path, codes=(401,))
    request(path, stranger, codes=(403, 404))
    request(path + "/track", stranger, codes=(403, 404))
    request(path + "/status", restaurant, {"status": "ACCEPTED"}, (409,))
    raw = json.dumps({"id": "smoke-" + oid, "type": "payment.succeeded",
                      "data": {"order_id": oid, "amount": created["total"]}}).encode()
    stamp = str(int(time.time()))
    sig = hmac.digest(secret, stamp.encode() + b"." + raw, "sha256").hex()
    signed = {"X-Signature": f"t={stamp},v1={sig}"}
    webhook = "/api/payments/webhook"
    request(webhook, None, raw + b" ", (401,), signed)
    request(webhook, None, raw, headers=signed)
    request(webhook, None, raw, (409,), signed)
    check(request(path, customer)["status"] == "PLACED", "automatic acceptance")

    def transition(who, status):
        check(request(path + "/status", who, {"status": status})["status"] == status, status)

    transition(restaurant, "ACCEPTED")
    transition(restaurant, "READY")
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        inbox = request(rider_path + "/offers", rider)
        if inbox["offers"]:
            break
        time.sleep(.1)
    else:
        raise SystemExit("No nearest offer within 10s. Use an isolated zone via --lat.")
    offer, = inbox["offers"]
    check(set(offer) == {"offer_id", "order_id"} and offer["order_id"] == oid, "offer shape")
    check(request(far_path + "/offers", far) == {"offers": []}, "unexpected second offer")
    accept = rider_path + "/offers/" + offer["offer_id"] + "/accept"
    request(accept, far, {}, (403, 404))
    observed_gap = None
    if args.verify_expiry:
        start = time.monotonic()
        time.sleep(27)
        check(request(rider_path + "/offers", rider)["offers"] == [offer], "early expiry")
        while time.monotonic() - start < 40:
            other = request(far_path + "/offers", far)["offers"]
            if other:
                break
            time.sleep(.25)
        else:
            raise SystemExit("Reoffer missing")
        observed_gap = round(time.monotonic() - start, 3)
        replacement, = other
        check(replacement["order_id"] == oid and replacement["offer_id"] != offer["offer_id"],
              "wrong replacement")
        late = request(accept, rider, {}, (409,))
        check(late["error"]["code"] == "OFFER_EXPIRED", "stale offer accepted")
        rider, rider_path = far, far_path
        accept = rider_path + "/offers/" + replacement["offer_id"] + "/accept"
    request(accept, rider, {})
    request(accept, rider, {})

    def frame(stream):
        for line in stream:
            if line.startswith(b"data:"):
                value = json.loads(line[5:])
                check(value["order_id"] == oid, "SSE leaked another order")
                return value
        raise SystemExit("SSE disconnected unexpectedly")

    with request(path + "/track", customer, stream=True) as stream:
        check(stream.headers.get_content_type() == "text/event-stream", "SSE content type")
        snapshot = frame(stream)
        check(snapshot["rider_id"] == rider["id"] and snapshot["eta_seconds"] > 0, "snapshot")
        latencies = []
        for n in range(5):
            position = dict(near, lng=73.8501 + n * .0001)
            request(rider_path + "/location", rider, position)
            start = time.monotonic()
            updated = frame(stream)
            latencies.append(round((time.monotonic() - start) * 1000, 2))
            check(updated["location"] == position and updated["eta_seconds"] > 0, "ping update")
        transition(rider, "PICKED_UP")
        check(frame(stream)["status"] == "PICKED_UP", "pickup event")
    with request(path + "/track", customer, stream=True) as stream:
        check(frame(stream)["status"] == "PICKED_UP", "reconnect snapshot")

    sources, functions = [], []
    for q in ("Where is my order?", "Why is it late?"):
        body = {"order_id": oid, "question": q}
        request("/api/support/ask", stranger, body, (403, 404))
        result = request("/api/support/ask", customer, body)
        check(result["order_id"] == oid and result["status"] == "PICKED_UP" and
              "PICKED_UP" in result["answer"] and result["tools"], "support grounding")
        sources.append(result["source"])
        functions.append(result["tools"])
    request("/api/admin/metrics", customer, codes=(403,))
    admin = os.getenv("ADMIN_TOKEN")
    if admin:
        request("/api/admin/metrics", {"token": admin})
        request("/api/admin/orders/" + oid + "/delay", {"token": admin})
    transition(rider, "DELIVERED")
    check(request(path, customer)["status"] == "DELIVERED", "order not delivered")
    print(json.dumps({"sse_ms_after_ping_response": latencies,
                      "observed_reoffer_s": observed_gap, "tools": functions,
                      "support_sources": sources, "admin_checked": bool(admin)}))
    if args.require_model:
        check(sources == ["model", "model"], "model provider verification failed")
        check(functions == [["get_tracking_eta"], ["get_delay_reason"]], "wrong model tools")


if __name__ == "__main__":
    main()
