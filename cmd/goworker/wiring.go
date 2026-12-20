package main

import (
	"github.com/NNull13/GoWorkerAI/internal/adapters/agents"
	"github.com/NNull13/GoWorkerAI/internal/adapters/storage/sqlite"
	gitworkspace "github.com/NNull13/GoWorkerAI/internal/adapters/workspace/git"
	"github.com/NNull13/GoWorkerAI/internal/daemon"
)

// daemonDeps is the composition root: it picks the adapters the daemon runs on.
func daemonDeps(stateDir string) daemon.Deps {
	return daemon.Deps{
		Dir: stateDir,
		OpenStore: func(path string) (daemon.Store, error) {
			store, err := sqlite.Open(path)
			if err != nil {
				return nil, err
			}
			return store, nil
		},
		Workspace: gitworkspace.New(),
		NewAgent:  agents.New,
		Specs:     agents.Specs(),
	}
}
