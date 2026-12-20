package main

import (
	"context"
	"embed"
	"io/fs"
	"log"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/wailsapp/wails/v3/pkg/application"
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
	starter, err := newLauncher(stateDir)
	if err != nil {
		log.Fatal(err)
	}
	hint := ""
	if err := starter.ensure(context.Background()); err != nil {
		hint = starter.startupHint(err)
		log.Print(hint)
	}
	data := newClientBackend(client.New(client.SocketPath(stateDir)), hint)
	app := application.New(application.Options{
		Name: "GoWorkerAI",
		Assets: application.AssetOptions{
			Handler:        newAssetHandler(application.AssetFileServerFS(assets), data),
			DisableLogging: true,
		},
		Mac: application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
	})
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "GoWorkerAI",
		URL:              "/",
		Width:            1240,
		Height:           850,
		MinWidth:         600,
		MinHeight:        520,
		BackgroundColour: application.NewRGB(12, 16, 22),
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
