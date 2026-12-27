//go:build !server

package main

import (
	"net/http"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// startFeed runs the feed once the app runs, so the notification services are ready.
func startFeed(desktopApp *application.App, run func()) {
	desktopApp.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go run()
	})
}

// guard changes nothing: only the window reaches its page.
func guard(page http.Handler) http.Handler { return page }
