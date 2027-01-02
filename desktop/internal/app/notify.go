package app

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// Notice is one operating-system notification. TaskID is empty when it is not
// about a task.
type Notice struct {
	ID     string
	TaskID string
	Title  string
	Body   string
}

// Notifier shows notices and the app badge. The desktop shell implements it
// with the operating system; tests record the calls.
type Notifier interface {
	Notify(Notice) error
	// SetBadge shows count on the app icon and clears the badge at zero.
	SetBadge(count int) error
}

// noticeAPI is the part of the daemon client that notifications read.
type noticeAPI interface {
	GetTask(ctx context.Context, id string) (client.Task, error)
	Inbox(ctx context.Context) (client.Inbox, error)
}

// NotifyPrefs chooses which notices the app shows and in which language.
type NotifyPrefs struct {
	Lang     string `json:"lang"`
	Approval bool   `json:"approval"`
	Failure  bool   `json:"failure"`
	Pause    bool   `json:"pause"`
	Mission  bool   `json:"mission"`
}

// Notice kinds, one per switch in the settings drawer.
const (
	noticeApproval = "approval"
	noticeFailure  = "failure"
	noticePause    = "pause"
	noticeMission  = "mission"
)

// inboxEvents are the task events after which the inbox can change.
var inboxEvents = map[string]bool{
	"awaiting_approval": true, "running": true, "queued": true, "paused": true, "failed": true,
	"interrupted": true, "succeeded": true, "cancelled": true, "handled": true, "repinned": true,
	"approval_approved": true, "approval_rejected": true, "approval_expired": true,
	"approval_cancelled": true, "approval_superseded": true, "approval_changes_requested": true,
	"coordinator_woken": true, "coordinator_budget_spent": true,
	"autonomy_paused": true, "autonomy_resumed": true,
	"delivery_started": true, "delivered": true, "delivery_failed": true,
	"trigger_error": true, "trigger_paused": true, "trigger_resumed": true, "config_published": true,
}

// Notifications turns daemon events into notices and keeps the app badge at
// the number of inbox items. Observe is called from one goroutine.
type Notifications struct {
	api   noticeAPI
	out   Notifier
	start time.Time

	mu    sync.Mutex
	prefs NotifyPrefs

	// sent holds the task and notice kind pairs already shown, and the triggers
	// that stopped working. A task that runs again and a trigger that works again
	// may notify again, so they are dropped then.
	sent  map[string]bool
	badge int
}

// NewNotifications shows notices through out for events at or after start.
// Every kind is on and the language is English until SetPrefs says otherwise.
func NewNotifications(api noticeAPI, out Notifier, start time.Time) *Notifications {
	return &Notifications{
		api: api, out: out, start: start, sent: map[string]bool{}, badge: -1,
		prefs: NotifyPrefs{Lang: "en", Approval: true, Failure: true, Pause: true, Mission: true},
	}
}

// SetPrefs replaces the preferences. An unknown language falls back to English.
func (n *Notifications) SetPrefs(prefs NotifyPrefs) {
	if _, ok := noticeText[prefs.Lang]; !ok {
		prefs.Lang = "en"
	}
	n.mu.Lock()
	n.prefs = prefs
	n.mu.Unlock()
}

func (n *Notifications) currentPrefs() NotifyPrefs {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.prefs
}

// Wrap serves POST /notifications/settings and passes every other request on.
func (n *Notifications) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/notifications/settings" {
			next.ServeHTTP(w, r)
			return
		}
		var prefs NotifyPrefs
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&prefs); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Code: "INVALID_REQUEST", Message: "invalid notification settings"})
			return
		}
		n.SetPrefs(prefs)
		writeJSON(w, http.StatusOK, map[string]bool{"saved": true})
	})
}

// Observe handles one page of feed events, an empty page included.
func (n *Notifications) Observe(ctx context.Context, events []client.Event) {
	refresh := n.badge < 0
	for _, event := range events {
		if event.TaskID == nil {
			if !event.At.Before(n.start) {
				refresh = refresh || inboxEvents[event.Kind]
				n.notifyTriggers(ctx, event)
			}
			continue
		}
		if event.Kind == "running" {
			for _, kind := range []string{noticeApproval, noticeFailure, noticePause, noticeMission} {
				delete(n.sent, *event.TaskID+"/"+kind)
			}
		}
		if event.At.Before(n.start) {
			continue
		}
		refresh = refresh || inboxEvents[event.Kind]
		n.notify(ctx, event)
	}
	if refresh {
		n.refreshBadge(ctx)
	}
}

// noticeKind says which kind of notice an event calls for, if any.
func noticeKind(event client.Event) (string, bool) {
	switch event.Kind {
	case "awaiting_approval":
		return noticeApproval, true
	case "failed", "interrupted":
		return noticeFailure, true
	case "paused":
		return noticePause, true
	case "succeeded":
		return noticeMission, true
	}
	return "", false
}

func (n *Notifications) notify(ctx context.Context, event client.Event) {
	kind, ok := noticeKind(event)
	if !ok {
		return
	}
	prefs := n.currentPrefs()
	if !map[string]bool{noticeApproval: prefs.Approval, noticeFailure: prefs.Failure, noticePause: prefs.Pause, noticeMission: prefs.Mission}[kind] {
		return
	}
	key := *event.TaskID + "/" + kind
	if n.sent[key] {
		return
	}
	found, err := n.api.GetTask(ctx, *event.TaskID)
	if err != nil {
		return
	}
	if kind == noticeMission && len(found.Children) == 0 {
		return
	}
	// The policy can approve in milliseconds; then nobody has to decide.
	if kind == noticeApproval && !n.asksPerson(ctx, *event.TaskID) {
		return
	}
	notice := buildNotice(prefs.Lang, kind, event, found)
	n.sent[key] = true
	if err := n.out.Notify(notice); err != nil {
		delete(n.sent, key)
	}
}

// notifyTriggers shows a notice for each trigger that stopped working. One
// failure is not enough: the inbox lists a trigger once it kept failing.
func (n *Notifications) notifyTriggers(ctx context.Context, event client.Event) {
	if event.Kind == "trigger_resumed" {
		var data struct {
			ID string `json:"trigger_id"`
		}
		if json.Unmarshal(event.Data, &data) == nil {
			delete(n.sent, triggerNotice(data.ID))
		}
		return
	}
	if event.Kind == "config_published" {
		n.forgetFixedTriggers(ctx)
		return
	}
	prefs := n.currentPrefs()
	if event.Kind != "trigger_error" || !prefs.Failure {
		return
	}
	inbox, err := n.api.Inbox(ctx)
	if err != nil {
		return
	}
	for _, item := range inbox.Items {
		key := triggerNotice(item.TriggerID)
		if item.Kind != client.InboxTrigger || n.sent[key] {
			continue
		}
		text := noticeText[prefs.Lang]
		notice := Notice{ID: fmt.Sprintf("%s-%d", key, event.Seq), Title: text["trigger.title"], Body: fmt.Sprintf(text["trigger.body"], item.Workflow)}
		n.sent[key] = n.out.Notify(notice) == nil
	}
}

// forgetFixedTriggers lets the triggers that a publication changed or removed
// notify again. They start over without an event that says they work.
func (n *Notifications) forgetFixedTriggers(ctx context.Context) {
	inbox, err := n.api.Inbox(ctx)
	if err != nil {
		return
	}
	failing := make(map[string]bool)
	for _, item := range inbox.Items {
		if item.Kind == client.InboxTrigger {
			failing[triggerNotice(item.TriggerID)] = true
		}
	}
	maps.DeleteFunc(n.sent, func(key string, _ bool) bool {
		return strings.HasPrefix(key, triggerNotice("")) && !failing[key]
	})
}

func triggerNotice(id string) string { return "trigger/" + id }

// asksPerson reports whether an approval of the task waits for a person.
func (n *Notifications) asksPerson(ctx context.Context, taskID string) bool {
	inbox, err := n.api.Inbox(ctx)
	return err == nil && slices.ContainsFunc(inbox.Items, func(item client.InboxItem) bool {
		return item.TaskID == taskID && item.Kind == client.InboxApproval
	})
}

func (n *Notifications) refreshBadge(ctx context.Context) {
	inbox, err := n.api.Inbox(ctx)
	if err != nil || len(inbox.Items) == n.badge {
		return
	}
	if err := n.out.SetBadge(len(inbox.Items)); err == nil {
		n.badge = len(inbox.Items)
	}
}

// noticeText holds the notification wording. The window's own text lives in
// the frontend catalog; notices are built here so they appear with the window hidden.
var noticeText = map[string]map[string]string{
	"en": {
		"approval.title":        "Approval needed",
		"approval.body":         "%s is waiting for your decision.",
		"failed.title":          "Task failed",
		"interrupted.title":     "Task interrupted",
		"failure.body":          "%s needs a look.",
		"pause.title":           "Task paused",
		"pause.body":            "%s: %s.",
		"trigger.title":         "A trigger stopped working",
		"trigger.body":          "%s does not start by itself anymore. The Cockpit says why.",
		"mission.title":         "Mission finished",
		"mission.body":          "%s and its subtasks are done.",
		"pause.provider_limit":  "the provider reached its limit",
		"pause.retry_window":    "the provider is busy and the task will retry later",
		"pause.login_required":  "log in to the provider, then resume",
		"pause.config_changed":  "its permissions changed, so continue or cancel it",
		"pause.budget":          "a daily budget is spent and it resumes on its own",
		"pause.decision_needed": "a value is missing, so choose the path to follow",
		"pause.answer_needed":   "an agent asks you something",
		"pause.start_approval":  "approve it so that it starts",
		"pause.other":           "paused",
	},
	"es": {
		"approval.title":        "Aprobación pendiente",
		"approval.body":         "%s espera tu decisión.",
		"failed.title":          "La tarea falló",
		"interrupted.title":     "Tarea interrumpida",
		"failure.body":          "%s necesita que la revises.",
		"pause.title":           "Tarea en pausa",
		"pause.body":            "%s: %s.",
		"trigger.title":         "Un disparador dejó de funcionar",
		"trigger.body":          "%s ya no arranca solo. La Cabina dice por qué.",
		"mission.title":         "Misión terminada",
		"mission.body":          "%s y sus subtareas están listas.",
		"pause.provider_limit":  "el proveedor alcanzó su límite",
		"pause.retry_window":    "el proveedor está ocupado y la tarea reintentará más tarde",
		"pause.login_required":  "inicia sesión en el proveedor y luego reanuda",
		"pause.config_changed":  "cambiaron sus permisos, así que continúala o cancélala",
		"pause.budget":          "se agotó un presupuesto diario y se reanuda sola",
		"pause.decision_needed": "falta un dato, así que elige el camino que debe seguir",
		"pause.answer_needed":   "un agente te pregunta algo",
		"pause.start_approval":  "apruébala para que empiece",
		"pause.other":           "en pausa",
	},
}

func buildNotice(lang, kind string, event client.Event, found client.Task) Notice {
	text := noticeText[lang]
	label := taskLabel(found)
	notice := Notice{ID: fmt.Sprintf("%s-%d", found.ID, event.Seq), TaskID: found.ID}
	switch kind {
	case noticeApproval:
		notice.Title, notice.Body = text["approval.title"], fmt.Sprintf(text["approval.body"], label)
	case noticeFailure:
		notice.Title, notice.Body = text[event.Kind+".title"], fmt.Sprintf(text["failure.body"], label)
	case noticePause:
		var data struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(event.Data, &data)
		reason, ok := text["pause."+data.Reason]
		if !ok {
			reason = text["pause.other"]
		}
		notice.Title, notice.Body = text["pause.title"], fmt.Sprintf(text["pause.body"], label, reason)
	default:
		notice.Title, notice.Body = text["mission.title"], fmt.Sprintf(text["mission.body"], label)
	}
	return notice
}

// taskLabel names a task by its summary or first text input, else its workflow.
func taskLabel(found client.Task) string {
	var inputs map[string]any
	if json.Unmarshal(found.Inputs, &inputs) == nil {
		if summary, ok := inputs["summary"].(string); ok && strings.TrimSpace(summary) != "" {
			return firstLineOf(summary)
		}
		for _, key := range []string{"brief", "request", "issue", "description", "task", "goal"} {
			if value, ok := inputs[key].(string); ok && strings.TrimSpace(value) != "" {
				return firstLineOf(value)
			}
		}
	}
	return found.Workflow + " " + found.ID
}

func firstLineOf(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if runes := []rune(line); len(runes) > 80 {
		return string(runes[:79]) + "…"
	}
	return line
}
