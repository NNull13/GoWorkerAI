package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/api"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/access"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/disk"
	"github.com/NNull13/GoWorkerAI/v2/internal/platform/process"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/github"
	"github.com/NNull13/GoWorkerAI/v2/internal/triggers/mail"
	"github.com/NNull13/GoWorkerAI/v2/internal/webhook"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// daemonStore is the persistence the daemon opens once it owns the state directory.
type daemonStore interface {
	storage.Store
	io.Closer
}

// serveDeps supplies the adapters needed to serve a state directory.
type serveDeps struct {
	ProviderProbes  map[string]func(context.Context) agents.Connection
	LimitReaders    map[string]agents.LimitReader
	ModelReaders    map[string]agents.ModelReader
	ProbeContext    context.Context
	NewBroker       func(workflows.Catalog, tools.Auditor) *tools.Broker
	NewBrokerForHub func(func() *hub.Hub) sessions.BrokerFactory
	// Dir is the private state directory the daemon owns.
	Dir string
	// OpenStore opens the durable store at path, inside Dir.
	OpenStore func(path string) (daemonStore, error)
	// Workspace isolates and captures the files each task changes.
	Workspace workspaces.Workspace
	// NewAgent builds the agent adapter registered under a name.
	NewAgent agents.Factory
	// GitHubAPI and OpenMail read what the github and mail triggers watch.
	GitHubAPI github.API
	// PullRequests opens and changes pull requests for the actions of workflows.
	PullRequests workspaces.PullRequests
	OpenMail     mail.Opener
	ProbeTool    access.ToolProbe
	Workshop     tools.Workshop
	// Specs lists the adapters manifests may reference. The CLI validates
	// manifests with the same list.
	Specs manifest.Adapters
	// FreeSpace reads the free bytes of a disk, so that no task starts on a
	// full one.
	FreeSpace func(path string) (uint64, error)
}

// serve runs the daemon until ctx is cancelled.
func serve(ctx context.Context, deps serveDeps) error {
	if deps.OpenStore == nil || deps.Workspace == nil || deps.NewAgent == nil {
		return errors.New("daemon: OpenStore, Workspace, and NewAgent are required")
	}
	// A stop signal and POST /shutdown both end ctx: there is one way to stop.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	dir, lock, err := lockStateDir(deps.Dir)
	if err != nil {
		return err
	}
	defer lock.Close()

	// What a killed daemon left running spends quota and writes to workspaces.
	processes := filepath.Join(dir, "processes")
	leftErr := process.EndLeftovers(processes)
	if leftErr != nil {
		log.Printf("end what the previous daemon left running: %v", leftErr)
	}
	ctx = process.WithRecords(ctx, processes)

	db, err := deps.OpenStore(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		return explainFullDisk(err, dir, freeSpace(dir))
	}
	defer db.Close()

	operatorToken, err := writeOperatorToken(dir)
	if err != nil {
		return err
	}
	defer removeOperatorToken(dir, operatorToken)

	listener, err := listenControlSocket(client.SocketPath(dir))
	if err != nil {
		return err
	}
	defer listener.Close()

	var app *hub.Hub
	var newBroker sessions.BrokerFactory
	if deps.NewBroker == nil && deps.NewBrokerForHub != nil {
		newBroker = deps.NewBrokerForHub(func() *hub.Hub { return app })
	}
	probeContext := deps.ProbeContext
	if probeContext == nil {
		probeContext = ctx
	}
	app = hub.New(hub.Deps{
		ProviderProbes: deps.ProviderProbes, LimitReaders: deps.LimitReaders, ModelReaders: deps.ModelReaders, ProbeContext: probeContext, BrokerFactory: newBroker, NewBroker: deps.NewBroker, StateDir: dir, Store: db, Workspace: deps.Workspace, NewAgent: deps.NewAgent, Specs: deps.Specs,
		GitHubAPI: deps.GitHubAPI, PullRequests: deps.PullRequests, OpenMail: deps.OpenMail, ProbeTool: deps.ProbeTool, Workshop: deps.Workshop,
		Uncertain: leftErr != nil,
		FreeSpace: deps.FreeSpace,
	})
	webhooks := webhook.NewServer(app, filepath.Join(dir, "webhooks"))
	httpServer := &http.Server{
		Handler:           api.NewHandler(app, db, operatorToken, api.WithShutdown(stop), api.WithWebhooks(webhooks.Status)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	workerDone := make(chan error, 1)
	go func() { workerDone <- app.Run(workerCtx) }()
	select {
	case <-app.Ready():
	case err := <-workerDone:
		return err
	}
	stopKeepAwake := startKeepAwake(workerCtx, app.KeepAwakeNeeded)
	defer stopKeepAwake()
	webhooksDone := make(chan struct{})
	go func() {
		defer close(webhooksDone)
		webhooks.Run(workerCtx)
	}()
	httpDone := make(chan error, 1)
	go func() { httpDone <- httpServer.Serve(listener) }()
	select {
	case <-ctx.Done():
	case err = <-httpDone:
	}
	stopWorker()
	<-webhooksDone
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		_ = httpServer.Close()
	}
	err = errors.Join(err, <-workerDone)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// minFreeSpace is about what the store needs to open and upgrade.
const minFreeSpace = 16 << 20

// explainFullDisk adds the likely cause to err when the disk of dir is nearly
// full, because the database then reports only an I/O error with a number.
func explainFullDisk(err error, dir string, free uint64) error {
	if free >= minFreeSpace {
		return err
	}
	return fmt.Errorf("the disk that holds %s is full (%d MiB free); free some space and start the daemon again: %w", dir, free>>20, err)
}

// freeSpace returns the bytes that the user may still write in dir. When the
// system does not say, it returns the largest number.
func freeSpace(dir string) uint64 {
	free, err := disk.Free(dir)
	if err != nil {
		return math.MaxUint64
	}
	return free
}

func lockStateDir(rawDir string) (string, *os.File, error) {
	dir, err := filepath.Abs(rawDir)
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", nil, err
	}
	if !info.IsDir() {
		return "", nil, fmt.Errorf("the state directory %s is not a directory", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", nil, fmt.Errorf("other users can open the state directory: run chmod 700 %q", dir)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", nil, err
	}
	if err := takeLock(lock); err != nil {
		_ = lock.Close()
		return "", nil, lockFailure(dir, err)
	}
	return dir, lock, nil
}

// lockWait is how long a daemon waits for the lock of the state directory. A
// daemon killed while it started a process leaves the lock to that process
// until it runs its program, which takes a moment on a busy machine.
const lockWait = 2 * time.Second

func takeLock(lock *os.File) error {
	for deadline := time.Now().Add(lockWait); ; time.Sleep(20 * time.Millisecond) {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return err
		}
	}
}

// lockFailure explains a refused lock of the state directory. When another
// process holds the lock, a daemon runs there and the system error adds
// nothing.
func lockFailure(dir string, err error) error {
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return fmt.Errorf("a daemon already runs for the state directory %s: goworker status shows it and goworker stop ends it", dir)
	}
	return fmt.Errorf("lock the state directory: %w", err)
}

// writeOperatorToken replaces the operator token with a fresh random one,
// readable only by the user. The hub never learns the token, so it cannot
// reach an agent's environment; only the CLI, desktop app and operator MCP
// read it from the state directory.
func writeOperatorToken(dir string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate operator token: %w", err)
	}
	token := hex.EncodeToString(raw)
	file, err := os.CreateTemp(dir, ".operator.token-*")
	if err != nil {
		return "", fmt.Errorf("write operator token: %w", err)
	}
	temp := file.Name()
	_, err = file.WriteString(token + "\n")
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(temp, 0o600)
	}
	if err == nil {
		err = os.Rename(temp, client.OperatorTokenPath(dir))
	}
	if err != nil {
		_ = os.Remove(temp)
		return "", fmt.Errorf("write operator token: %w", err)
	}
	return token, nil
}

// removeOperatorToken deletes the token file only while it still holds token,
// so a daemon that shuts down late never removes the token of a newer daemon.
func removeOperatorToken(dir, token string) {
	path := client.OperatorTokenPath(dir)
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if subtle.ConstantTimeCompare(bytes.TrimSpace(raw), []byte(token)) == 1 {
		_ = os.Remove(path)
	}
}

// maxSocketPath is the longest path a Unix socket can have on this system: the
// size of the address field, less its terminating zero byte.
var maxSocketPath = len(syscall.RawSockaddrUnix{}.Path) - 1

func listenControlSocket(socket string) (net.Listener, error) {
	if len(socket) > maxSocketPath {
		return nil, fmt.Errorf("the control socket path %s is %d bytes long and this system allows %d; use a shorter state directory", socket, len(socket), maxSocketPath)
	}
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("control path is not a socket: %s", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}
