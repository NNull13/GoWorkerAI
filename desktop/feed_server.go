//go:build server

package main

import (
	"net/http"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/NNull13/GoWorkerAI/desktop/internal/app"
)

// startFeed runs the feed at once: a build for the browser never says that the app started.
func startFeed(_ *application.App, run func()) {
	go run()
}

// guard protects a page that any site open in the same browser can reach.
func guard(page http.Handler) http.Handler { return app.OwnPageOnly(page) }
