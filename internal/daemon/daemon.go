// Package daemon serves the local control socket and owns the task scheduler.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/manifest"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/workspaces"
)

// Store is the persistence the daemon opens once it owns the state directory.
type Store interface {
	storage.Store
	io.Closer
}

// Deps carries everything Serve needs from the composition root. The daemon
// imports no adapter package: cmd/goworker builds each field.
type Deps struct {
	// Dir is the private state directory the daemon owns.
	Dir string
	// OpenStore opens the durable store at path, inside Dir.
	OpenStore func(path string) (Store, error)
	// Workspace isolates and captures the files each task changes.
	Workspace workspaces.Workspace
	// NewAgent builds the agent adapter registered under a name.
	NewAgent agents.Factory
	// Specs lists the adapters manifests may reference. The CLI validates
	// manifests with the same list.
	Specs manifest.Adapters
}

type server struct {
	dir      string
	db       storage.Store
	ws       workspaces.Workspace
	newAgent agents.Factory
	specs    manifest.Adapters
	catalogs catalogMemo
	wake     chan struct{}
	policy   sync.Mutex
	mu       sync.Mutex
	id       string
	stop     context.CancelFunc
}

// SocketPath returns the local control socket for a state directory.
func SocketPath(dir string) string { return client.SocketPath(dir) }

// Serve runs the daemon until ctx is cancelled.
func Serve(ctx context.Context, deps Deps) error {
	if deps.OpenStore == nil || deps.Workspace == nil || deps.NewAgent == nil {
		return errors.New("daemon: OpenStore, Workspace, and NewAgent are required")
	}
	dir, err := filepath.Abs(deps.Dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("state directory must be private: %s", dir)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("state directory is already owned by a daemon: %w", err)
	}

	db, err := deps.OpenStore(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.Recover(ctx); err != nil {
		return fmt.Errorf("recover task state: %w", err)
	}
	socket := SocketPath(dir)
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("control path is not a socket: %s", socket)
		}
		if err := os.Remove(socket); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0o600); err != nil {
		return err
	}

	s := &server{dir: dir, db: db, ws: deps.Workspace, newAgent: deps.NewAgent, specs: deps.Specs, wake: make(chan struct{}, 1)}
	httpServer := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second}
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		s.schedule(workerCtx)
	}()
	httpDone := make(chan error, 1)
	go func() { httpDone <- httpServer.Serve(listener) }()
	select {
	case <-ctx.Done():
	case err = <-httpDone:
	}
	stopWorker()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		_ = httpServer.Close()
	}
	<-workerDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *server) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *server) schedule(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := s.db.Expire(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("expire approvals: %v", err)
		}
		if err := s.cleanupTerminal(ctx); err != nil && ctx.Err() == nil {
			log.Printf("cleanup terminal workspaces: %v", err)
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
			continue
		}
		task, err := s.db.Claim(ctx)
		if err == nil {
			s.run(ctx, task)
			continue
		}
		if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrPaused) && ctx.Err() == nil {
			log.Printf("claim task: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-tick.C:
		}
	}
}

func (s *server) stopTask(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.id == id && s.stop != nil {
		s.stop()
	}
}
