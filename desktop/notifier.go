package main

import (
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/dock"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/NNull13/GoWorkerAI/desktop/internal/app"
)

var errUnavailable = errors.New("system service unavailable")

// systemNotifier shows notices through the operating system.
type systemNotifier struct {
	notes                     *notifications.NotificationService
	badge                     *dock.DockService
	notesService, dockService *optionalService
	// authorize asks once for permission to notify, when the first notice is due.
	authorize sync.Once
}

func newSystemNotifier() *systemNotifier {
	notes, badge := notifications.New(), dock.New()
	return &systemNotifier{
		notes: notes, badge: badge,
		notesService: &optionalService{inner: notes}, dockService: &optionalService{inner: badge},
	}
}

func (s *systemNotifier) services() []application.Service {
	return []application.Service{application.NewService(s.notesService), application.NewService(s.dockService)}
}

// Notify shows notice. Its task travels with it so a click can open it.
func (s *systemNotifier) Notify(notice app.Notice) error {
	if !s.notesService.ready.Load() {
		return errUnavailable
	}
	s.authorize.Do(func() {
		if allowed, err := s.notes.CheckNotificationAuthorization(); err == nil && allowed {
			return
		}
		if _, err := s.notes.RequestNotificationAuthorization(); err != nil {
			log.Printf("notification permission: %v", err)
		}
	})
	err := s.notes.SendNotification(notifications.NotificationOptions{
		ID: notice.ID, Title: notice.Title, Body: notice.Body,
		Data: map[string]any{"task": notice.TaskID},
	})
	if err != nil {
		log.Printf("notification: %v", err)
	}
	return err
}

// SetBadge shows count on the app icon and removes the badge at zero.
func (s *systemNotifier) SetBadge(count int) error {
	if !s.dockService.ready.Load() {
		return errUnavailable
	}
	if count == 0 {
		return s.badge.RemoveBadge()
	}
	return s.badge.SetBadge(strconv.Itoa(count))
}

// openOnClick brings window forward on the task of a clicked notification.
func (s *systemNotifier) openOnClick(window *application.WebviewWindow) {
	s.notes.OnNotificationResponse(func(result notifications.NotificationResult) {
		if result.Error != nil {
			log.Printf("notification response: %v", result.Error)
			return
		}
		window.UnMinimise()
		window.Show()
		window.Focus()
		id, ok := result.Response.UserInfo["task"].(string)
		if !ok || id == "" {
			return
		}
		quoted, err := json.Marshal(id)
		if err == nil {
			window.ExecJS("openCockpitTask(" + string(quoted) + ")")
		}
	})
}
