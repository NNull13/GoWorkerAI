module github.com/NNull13/GoWorkerAI/desktop

go 1.27.0

toolchain go1.27.5

require (
	git.sr.ht/~jackmordaunt/go-toast/v2 v2.0.3 // indirect
	github.com/coder/websocket v1.8.17 // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/go-ole/go-ole v1.3.0 // indirect
	github.com/godbus/dbus/v5 v5.2.4 // indirect
	golang.org/x/image v0.45.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/term v0.49.0 // indirect
	golang.org/x/text v0.42.0 // indirect
)

require (
	github.com/NNull13/GoWorkerAI/v2 v2.0.0
	github.com/wailsapp/wails/v3 v3.1.0
)

replace github.com/NNull13/GoWorkerAI/v2 => ../
