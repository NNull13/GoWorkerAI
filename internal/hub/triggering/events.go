package triggering

import (
	"cmp"
	"errors"
	"strings"
	"unicode"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers"
)

func triggerEvent(id, item string, kind tasks.EventKind, reason string) storage.TriggerEvent {
	return storage.TriggerEvent{Kind: kind, ID: id, Item: item, Reason: reason}
}

func itemEvent(id string, item triggers.Item, kind tasks.EventKind, reason string) storage.TriggerEvent {
	event := triggerEvent(id, item.Key, kind, reason)
	event.Title = itemTitle(item)
	return event
}

// itemTitle is what a person recognizes an item by, on one line: its title or,
// for a mail that the trigger does not read, its sender.
func itemTitle(item triggers.Item) string {
	return triggers.Trunc(maxTriggerTitle, oneLine(cmp.Or(item.Title, item.By)))
}

// recovery returns the event of a trigger that was failing and works again.
func recovery(state storage.TriggerState) []storage.TriggerEvent {
	if state.Failures < FailingAfter {
		return nil
	}
	return []storage.TriggerEvent{triggerEvent(state.ID, "", tasks.TriggerResumed, "recovered")}
}

// admission classifies the result of admitting a trigger item.
type admission int

// triggerOutcome classifies an admission and returns its audit event, if any.
// Reasons never carry input values: template and validation errors name the
// input and the problem only.
func triggerOutcome(id string, item triggers.Item, duplicate bool, err error) (admission, storage.TriggerEvent) {
	var failure *fault.Error
	var limit *storage.TriggerLimitError
	var refusal *intake.RailError
	switch {
	case duplicate, errors.As(err, &failure) && failure.Kind == fault.IdempotencyConflict:
		return admitted, itemEvent(id, item, tasks.TriggerSkipped, "duplicate")
	case err == nil:
		return admitted, storage.TriggerEvent{}
	case errors.As(err, &limit):
		return deferred, itemEvent(id, item, tasks.TriggerSkipped, limit.Limit)
	case errors.Is(err, storage.ErrTriggerPaused), errors.Is(err, storage.ErrAutonomyPaused):
		return held, storage.TriggerEvent{}
	case errors.As(err, &refusal):
		event := itemEvent(id, item, tasks.RailBlockedAdmission, refusal.Code)
		event.Detail, event.Facts = refusal.Detail, refusal.Facts
		return rejected, event
	case errors.As(err, &failure) && failure.Kind == fault.InputInvalid:
		return rejected, itemEvent(id, item, tasks.TriggerError, triggerDiagnostic("invalid trigger inputs", err))
	default:
		return failed, itemEvent(id, item, tasks.TriggerError, triggerDiagnostic("trigger admission failed", err))
	}
}

// triggerDiagnostic joins a summary and an error on one line of at most
// MaxTriggerDiagnostic bytes.
func triggerDiagnostic(summary string, err error) string {
	text := summary
	if err != nil {
		text += ": " + err.Error()
	}
	return triggers.Trunc(intake.MaxTriggerDiagnostic, oneLine(text))
}

// oneLine joins the words of a text with spaces. It drops the characters that
// a terminal obeys or that change the order in which the text shows.
func oneLine(text string) string {
	return strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
	}), " ")
}
