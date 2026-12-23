package main

import (
	"context"
	"embed"
	"io/fs"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/NNull13/GoWorkerAI/desktop/internal/app"
	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
	"github.com/NNull13/GoWorkerAI/v2/client"
)

//go:embed frontend
var frontend embed.FS

func main() {
	assets, err := fs.Sub(frontend, "frontend")
	if err != nil {
		log.Fatal(err)
	}
	stateDir, err := client.DefaultStateDir()
	if err != nil {
		log.Fatal(err)
	}
	starter, err := daemon.NewLauncher(stateDir)
	if err != nil {
		log.Fatal(err)
	}
	hint := ""
	err = starter.Ensure(context.Background())
	if err != nil || starter.Remote() {
		hint = starter.StartupHint(err)
	}
	if err != nil {
		log.Print(hint)
	}
	ctx, cancel := context.WithCancel(context.Background())
	data := app.NewClientBackend(client.New(client.SocketPath(stateDir)), hint)
	system := newSystemNotifier()
	notes := data.Notifications(system)
	var desktopApp *application.App
	copyText := func(value string) bool {
		return application.InvokeSyncWithResult(func() bool { return desktopApp.Clipboard.SetText(value) })
	}
	chooseFolder := func() (string, error) {
		return desktopApp.Dialog.OpenFile().CanChooseDirectories(true).CanChooseFiles(false).CanCreateDirectories(true).PromptForSingleSelection()
	}
	desktopApp = application.New(application.Options{
		Name:     "GoWorkerAI",
		Services: system.services(),
		Assets: application.AssetOptions{
			Handler:        notes.Wrap(app.NewAssetHandler(application.AssetFileServerFS(assets), data, copyText, chooseFolder)),
			DisableLogging: true,
		},
		Mac: application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
		// On Linux the window manager groups windows and finds the icon by this name.
		Linux: application.LinuxOptions{ProgramName: "goworkerai"},
	})
	window := desktopApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "GoWorkerAI",
		URL:              "/",
		Width:            1240,
		Height:           850,
		MinWidth:         600,
		MinHeight:        520,
		BackgroundColour: application.NewRGB(12, 16, 22),
	})
	system.openOnClick(window)
	// The feed starts once the app runs, so the notification services are ready.
	desktopApp.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go data.RunFeed(ctx)
	})
	err = desktopApp.Run()
	cancel()
	if err != nil {
		log.Fatal(err)
	}
}
