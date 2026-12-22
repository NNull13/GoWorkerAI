package main

import (
	"context"
	"embed"
	"io/fs"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/desktop/internal/app"
	"github.com/NNull13/GoWorkerAI/desktop/internal/daemon"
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
	if err := starter.Ensure(context.Background()); err != nil {
		hint = starter.StartupHint(err)
		log.Print(hint)
	}
	ctx, cancel := context.WithCancel(context.Background())
	data := app.NewClientBackend(client.New(client.SocketPath(stateDir)), stateDir, hint)
	go data.RunFeed(ctx)
	var desktopApp *application.App
	copyText := func(value string) bool {
		return application.InvokeSyncWithResult(func() bool { return desktopApp.Clipboard.SetText(value) })
	}
	desktopApp = application.New(application.Options{
		Name: "GoWorkerAI",
		Assets: application.AssetOptions{
			Handler:        app.NewAssetHandler(application.AssetFileServerFS(assets), data, copyText),
			DisableLogging: true,
		},
		Mac: application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
		// On Linux the window manager groups windows and finds the icon by this name.
		Linux: application.LinuxOptions{ProgramName: "goworkerai"},
	})
	desktopApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "GoWorkerAI",
		URL:              "/",
		Width:            1240,
		Height:           850,
		MinWidth:         600,
		MinHeight:        520,
		BackgroundColour: application.NewRGB(12, 16, 22),
	})
	err = desktopApp.Run()
	cancel()
	if err != nil {
		log.Fatal(err)
	}
}
