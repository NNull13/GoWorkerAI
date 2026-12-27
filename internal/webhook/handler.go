package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/webhook"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const (
	route = "/hooks/"
	// maxBody bounds a request. The events of GitHub are well below it.
	maxBody = 1 << 20
	// maxPerMinute bounds what a sender with the key can make the store write.
	maxPerMinute = 60
	// retryAfter is what a sender waits when the trigger takes nothing now.
	retryAfter = "60"
)

// Reasons why the last request of a trigger was refused.
const (
	refusedNoKey   = "no_key"
	refusedKey     = "wrong_key"
	refusedClock   = "wrong_time"
	refusedLimit   = "limit"
	refusedPaused  = "paused"
	refusedRequest = "invalid"
)

type refusal struct {
	at     time.Time
	reason string
}

// handler answers POST /hooks/ID.
type handler struct {
	hub Hub
	now func() time.Time

	mu       sync.Mutex
	refusals map[string]refusal
	recent   map[string][]time.Time
}

func newHandler(h Hub, now func() time.Time) *handler {
	return &handler{hub: h, now: now, refusals: make(map[string]refusal), recent: make(map[string][]time.Time)}
}

// limitedTo returns the routes for a sender that names one of the hosts of the
// settings. So a tunnel to this port brings nothing under its own address until
// that address is published.
func (h *handler) limitedTo(settings workflows.Webhooks) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+route+"{id}", h.receive)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ownHost(r.Host, settings) {
			answer(w, http.StatusMisdirectedRequest, "WRONG_ADDRESS", "this address is not the one of the webhooks")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// ownHost reports whether a sender asked for this computer by a name that the
// reach needs: always as the computer itself, in a network also by a private
// address or a local name, and from outside also by the published address.
func ownHost(host string, settings workflows.Webhooks) bool {
	name := host
	if bare, _, err := net.SplitHostPort(host); err == nil {
		name = bare
	}
	name = strings.ToLower(strings.Trim(name, "[]"))
	network := settings.Reach == workflows.ReachNetwork
	if address, err := netip.ParseAddr(name); err == nil {
		return address.IsLoopback() || network && (address.IsPrivate() || address.IsLinkLocalUnicast())
	}
	if name == "localhost" || network && localName(name) {
		return true
	}
	public, err := url.Parse(settings.PublicURL)
	return err == nil && name != "" && name == strings.ToLower(public.Hostname())
}

func (h *handler) receive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	key, err := h.hub.WebhookKey(id)
	if err != nil {
		log.Printf("webhooks: read the key of a trigger: %v", err)
		answer(w, http.StatusInternalServerError, "INTERNAL", "the request could not be handled")
		return
	}
	// The plain key is checked before anything else is read.
	proof := proofOf(r.Header)
	if proof.kind == proofNone || proof.kind == proofKey && !proof.matches(key, nil) {
		h.refuseKey(w, id, key, proof)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		if _, large := errors.AsType[*http.MaxBytesError](err); large {
			answer(w, http.StatusRequestEntityTooLarge, "TOO_LARGE", "the body is larger than 1 MiB")
			return
		}
		answer(w, http.StatusBadRequest, "INVALID_REQUEST", "the body could not be read")
		return
	}
	if !proof.matches(key, body) {
		h.refuseKey(w, id, key, proof)
		return
	}
	now := h.now()
	if !proof.timely(now) {
		h.refuse(id, refusedClock)
		answer(w, http.StatusUnauthorized, "WRONG_TIME", "the signed time is more than 5 minutes away: check the clocks")
		return
	}
	if !h.allow(id, now) {
		h.refuse(id, refusedLimit)
		w.Header().Set("Retry-After", retryAfter)
		answer(w, http.StatusTooManyRequests, "LIMIT", "too many requests in a minute")
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	if event == "ping" {
		// GitHub asks whether the address works.
		accept(w, false)
		return
	}
	item, err := webhook.Item(proof.itemKey(r.Header, body), r.Header.Get("Content-Type"), event, body)
	if err != nil {
		h.refuse(id, refusedRequest)
		answer(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	h.admit(r.Context(), w, id, item)
}

// admit answers after the task is in the store.
func (h *handler) admit(ctx context.Context, w http.ResponseWriter, id string, item triggers.Item) {
	_, duplicate, err := h.hub.ReceiveWebhook(ctx, id, item)
	failure, known := errors.AsType[*fault.Error](err)
	switch {
	case err == nil:
		accept(w, duplicate)
	case errors.Is(err, storage.ErrTriggerLimit):
		h.refuse(id, refusedLimit)
		w.Header().Set("Retry-After", retryAfter)
		answer(w, http.StatusTooManyRequests, "LIMIT", "the trigger reached its limit")
	case errors.Is(err, storage.ErrTriggerPaused), errors.Is(err, storage.ErrAutonomyPaused):
		h.refuse(id, refusedPaused)
		w.Header().Set("Retry-After", retryAfter)
		answer(w, http.StatusServiceUnavailable, "PAUSED", "the trigger is paused")
	case errors.Is(err, storage.ErrNotFound):
		denied(w)
	case known && failure.Kind == fault.IdempotencyConflict:
		answer(w, http.StatusConflict, "CONFLICT", "that key already belongs to another request")
	case known && failure.Kind == fault.InputInvalid:
		h.refuse(id, refusedRequest)
		answer(w, http.StatusUnprocessableEntity, "INVALID_INPUTS", "the request does not have what the workflow needs")
	default:
		h.refuse(id, refusedRequest)
		log.Printf("webhooks: trigger %s: %v", id, err)
		answer(w, http.StatusConflict, "REFUSED", "the request could not start a task")
	}
}

// refuseKey gives the same answer whether the trigger exists or not.
func (h *handler) refuseKey(w http.ResponseWriter, id, key string, proof proof) {
	switch {
	case key == "":
		// Nothing to tell: the trigger has no key or does not exist.
	case proof.kind == proofNone:
		h.refuse(id, refusedNoKey)
	default:
		h.refuse(id, refusedKey)
	}
	denied(w)
}

func (h *handler) refuse(id, reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refusals[id] = refusal{at: h.now().UTC(), reason: reason}
}

func (h *handler) lastRefusal(id string) (refusal, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	last, ok := h.refusals[id]
	return last, ok
}

// allow counts a request with the right key, up to maxPerMinute.
func (h *handler) allow(id string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	recent := h.recent[id]
	for len(recent) > 0 && now.Sub(recent[0]) >= time.Minute {
		recent = recent[1:]
	}
	if len(recent) >= maxPerMinute {
		h.recent[id] = recent
		return false
	}
	h.recent[id] = append(recent, now)
	return true
}

func accept(w http.ResponseWriter, duplicate bool) {
	writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true, "duplicate": duplicate})
}

func denied(w http.ResponseWriter) {
	answer(w, http.StatusUnauthorized, "KEY_REQUIRED", "send the key of the webhook")
}

func answer(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
