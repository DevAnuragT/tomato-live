package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

func (s snapshot) reason() string {
	switch {
	case s.Status == "CANCELLED" || s.Status == "DELIVERED":
		return "UNKNOWN"
	case !s.paid:
		return "PAYMENT_PENDING"
	case s.Stale:
		return "RIDER_OFFLINE"
	case s.Status == "READY" && s.Rider == nil:
		if !s.pending && s.timedOut {
			return "OFFER_TIMEOUT"
		}
		if !s.pending && s.waiting {
			return "NO_AVAILABLE_RIDER"
		}
	case s.overdue && s.latePrep:
		return "RESTAURANT_DELAY"
	case s.overdue && s.Status == "PICKED_UP" && s.lateDelivery:
		return "DELIVERY_DELAY"
	}
	return "UNKNOWN"
}

var explanations = map[string]string{
	"PAYMENT_PENDING":    "Payment confirmation is pending.",
	"RESTAURANT_DELAY":   "The promised time passed before the restaurant marked the order ready.",
	"NO_AVAILABLE_RIDER": "Dispatch is still looking for an available rider.",
	"OFFER_TIMEOUT":      "A previous rider offer expired without acceptance.",
	"RIDER_OFFLINE":      "The assigned rider's location is stale. A reliable arrival estimate is unavailable.",
	"DELIVERY_DELAY":     "The promised time passed while delivery was in progress.",
	"UNKNOWN":            "The records do not establish a delay reason.",
}

var toolNames = map[string]string{
	"get_order_status":  "Check order status or payment.",
	"get_dispatch_info": "Check rider assignment.",
	"get_tracking_eta":  "Locate the order or estimate arrival.",
	"get_delay_reason":  "Explain why an order is late.",
}

// Allow only non-identifying intent words. Names, addresses, credentials,
// coordinates and arbitrary instructions never go into the provider message.
var intentWords = regexp.MustCompile(`[\p{L}\p{N}_]+`)

func modelQuestion(q string) string {
	var terms []string
	for _, word := range intentWords.FindAllString(strings.ToLower(q), -1) {
		switch word {
		case "where", "is", "my", "order", "why", "it", "late", "delayed", "delay", "when", "will", "arrive", "eta", "status", "tracking", "track", "delivery", "payment", "paid", "assigned", "rider", "location", "dispatch", "how", "long", "taking", "has", "been", "time", "reason", "for", "the":
			terms = append(terms, word)
		}
	}
	if len(terms) == 0 {
		return "order status"
	}
	return strings.Join(terms, " ") + "?"
}

var modelSlots = make(chan struct{}, 8)
var modelHTTP = &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Tool arguments deliberately cannot encode a customer or order. The binding
// is supplied by the authenticated request, never by model output.
func selectTool(ctx context.Context, q string) string {
	base, model := os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_MODEL")
	if base == "" || model == "" {
		return ""
	}
	select {
	case modelSlots <- struct{}{}:
		defer func() { <-modelSlots }()
	default:
		return ""
	}
	var tools []any
	for _, name := range []string{"get_tracking_eta", "get_delay_reason", "get_order_status", "get_dispatch_info"} {
		desc := toolNames[name]
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
			"name": name, "description": desc, "parameters": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		}})
	}
	base = strings.TrimRight(base, "/")
	native := strings.HasSuffix(base, "/api")
	prompt := "Call exactly one function and never call multiple functions. Choose get_tracking_eta for order location or ETA, get_delay_reason for why an order is late or delayed, get_order_status for status or payment, get_dispatch_info for rider assignment. Use empty object {} arguments."
	if native {
		prompt = "Respond only with a single <tool_call> JSON function call </tool_call>. Call get_tracking_eta for location and get_delay_reason for lateness. No arguments or explanation."
	}
	messages := []map[string]string{
		{"role": "system", "content": prompt},
		{"role": "user", "content": modelQuestion(q)},
	}
	url := base + "/chat/completions"
	payload := map[string]any{"model": model, "messages": messages, "tools": tools, "tool_choice": "required", "parallel_tool_calls": false, "temperature": 0, "max_tokens": 128}
	if native {
		url = base + "/chat"
		payload = map[string]any{"model": model, "messages": messages, "tools": tools, "stream": false, "think": false, "options": map[string]any{"temperature": 0, "num_predict": 128}}
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(b))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	if key := os.Getenv("LLM_API_KEY"); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := modelHTTP.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ""
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 32768))
	if native {
		var out struct {
			Message struct {
				Calls []struct {
					Function struct {
						Name      string
						Arguments map[string]any
					}
				} `json:"tool_calls"`
			}
		}
		if dec.Decode(&out) != nil || len(out.Message.Calls) != 1 {
			return ""
		}
		f := out.Message.Calls[0].Function
		if toolNames[f.Name] == "" || f.Arguments == nil || len(f.Arguments) != 0 {
			return ""
		}
		return f.Name
	}
	var out struct {
		Choices []struct {
			Message struct {
				Calls []struct {
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
		}
	}
	if dec.Decode(&out) != nil || len(out.Choices) != 1 || len(out.Choices[0].Message.Calls) != 1 {
		return ""
	}
	f := out.Choices[0].Message.Calls[0].Function
	var args map[string]any
	if toolNames[f.Name] == "" || json.Unmarshal([]byte(f.Arguments), &args) != nil || args == nil || len(args) > 0 {
		return ""
	}
	return f.Name
}

func (a *App) ask(w http.ResponseWriter, r *http.Request) {
	actor := current(r)
	if actor.Role != "customer" {
		reject(w, r, fail(403, "FORBIDDEN", "Customer access required"))
		return
	}
	var input struct {
		ID       string `json:"order_id"`
		Question string `json:"question"`
	}
	if decode(r, &input) != nil || len(input.Question) > 512 || strings.TrimSpace(input.Question) == "" {
		reject(w, r, fail(400, "INVALID_QUESTION", "Provide an order ID and question up to 512 bytes"))
		return
	}
	if _, err := a.readSnapshot(r.Context(), actor, input.ID); err != nil {
		reject(w, r, err)
		return
	}
	tool := selectTool(r.Context(), input.Question)
	source := "model"
	if tool == "" {
		source = "fallback"
		tool = "get_tracking_eta"
		q := strings.ToLower(input.Question)
		if strings.Contains(q, "late") || strings.Contains(q, "delay") || strings.Contains(q, "why") {
			tool = "get_delay_reason"
		}
	}
	a.runTool(w, r, input.ID, tool, source)
}

func (a *App) delay(w http.ResponseWriter, r *http.Request) {
	if current(r).Role != "admin" {
		reject(w, r, fail(403, "FORBIDDEN", "Admin access required"))
		return
	}
	a.runTool(w, r, param(r, "id"), "get_delay_reason", "ops")
}

// Re-read after provider latency. Render verified facts only. Untrusted model
// prose and external IDs never reach the customer or SQL.
func (a *App) runTool(w http.ResponseWriter, r *http.Request, id, tool, source string) {
	s, err := a.readSnapshot(r.Context(), current(r), id)
	if err != nil {
		reject(w, r, err)
		return
	}
	reason := s.reason()
	answer := "Order status is " + s.Status + "."
	switch tool {
	case "get_delay_reason":
		if reason == "UNKNOWN" && s.overdue && s.Status != "CANCELLED" && s.Status != "DELIVERED" {
			answer += " The promised time has passed."
		}
		answer += " " + explanations[reason]
	case "get_order_status":
		if s.paid {
			answer += " Payment confirmed."
		}
	case "get_tracking_eta", "get_dispatch_info":
		if s.Rider != nil {
			answer += " A rider is assigned."
			if s.Stale {
				if reason == "UNKNOWN" && s.overdue && s.Status != "CANCELLED" && s.Status != "DELIVERED" {
					answer += " The promised time has passed."
				}
				answer += " " + explanations[reason]
			} else if tool == "get_tracking_eta" {
				answer += fmt.Sprintf(" Latest rider coordinates are %.5f, %.5f.", s.Location.Lat, s.Location.Lng)
			}
		} else if s.Status == "READY" {
			if s.pending {
				answer += " Waiting for a rider to accept."
			} else {
				answer += " Awaiting assignment."
			}
		}
	}
	a.addETA(r.Context(), &s)
	if s.ETA != nil {
		answer += fmt.Sprintf(" Estimated arrival in %d minutes.", (*s.ETA+59)/60)
	}
	send(w, 200, map[string]any{"order_id": s.ID, "status": s.Status, "answer": answer, "eta_seconds": s.ETA, "delay_reason": reason, "source": source, "tools": []string{tool}, "as_of": s.At})
}
