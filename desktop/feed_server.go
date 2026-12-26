//go:build server

package main

import "github.com/wailsapp/wails/v3/pkg/application"

// startFeed runs the feed at once: a build for the browser never says that the app started.
func startFeed(_ *application.App, run func()) {
	go run()
}
