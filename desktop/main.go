package main

import (
	"embed"
	"io/fs"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed frontend
var frontend embed.FS

func main() {
	assets, err := fs.Sub(frontend, "frontend")
	if err != nil {
		log.Fatal(err)
	}
	data, err := loadFixture()
	if err != nil {
		log.Fatal(err)
	}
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
