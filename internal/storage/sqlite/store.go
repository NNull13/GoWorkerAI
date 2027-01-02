// Package sqlite persists run state and its audit trail in SQLite.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	driver "modernc.org/sqlite"
	sqlitelib "modernc.org/sqlite/lib"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
)

const (
	applicationID = 1196900681 // 'GWAI' (0x47574149)
	schemaVersion = 15
	// baselineVersion is the oldest schema that migrations upgrade. Older
	// databases come from development builds and are refused.
	baselineVersion = 8

	taskPrefix     = "t"
	approvalPrefix = "ap"
	attemptPrefix  = "at"

	maxRevisionBytes   = 2 << 20 // 2 MiB
	maxInputsBytes     = storage.MaxTaskInputsBytes
	maxRequestKeyBytes = 128
	maxEvidenceBytes   = 64 << 10  // 64 KiB
	maxSubjectBytes    = 256 << 10 // 256 KiB
	maxFeedbackBytes   = 8 << 10   // 8 KiB
	maxEventDataBytes  = 64 << 10  // 64 KiB

	errUnsupportedSchema = "state store schema is not supported: move the state directory aside and start again"
	errNewerSchema       = "state store schema version %d is newer than this build supports (%d): use a newer goworker"
	// errBackupSchema goes after errNewerSchema when the upgrade left a copy.
	errBackupSchema = ", or go back to the state from before the upgrade: move %s and its -wal and -shm files away, and copy %s to its name"
)

// Store implements storage.Store on top of SQLite.
type Store struct {
	db           *sql.DB
	readDB       *sql.DB
	now          func() time.Time
	notify       atomic.Pointer[func()]
	scopedNotify atomic.Pointer[func([]string)]
	// temp is the file backing a ":memory:" store, removed on Close.
	temp string
}

var _ storage.Store = (*Store)(nil)

func formatID(prefix string, n int64) string {
	return fmt.Sprintf("%s_%04d", prefix, n)
}

func parseID(prefix, s string) (int64, error) {
	full := prefix + "_"
	if !strings.HasPrefix(s, full) {
		return 0, fmt.Errorf("%w: invalid %s id %q", storage.ErrNotFound, prefix, s)
	}
	digits := s[len(full):]
	if digits == "" {
		return 0, fmt.Errorf("%w: invalid %s id %q", storage.ErrNotFound, prefix, s)
	}
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, fmt.Errorf("%w: invalid %s id %q", storage.ErrNotFound, prefix, s)
		}
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%w: invalid %s id %q", storage.ErrNotFound, prefix, s)
	}
	return n, nil
}

func commonPragmas() []string {
	return []string{
		"busy_timeout(5000)",
		"foreign_keys(1)",
		"synchronous(NORMAL)",
		"temp_store(MEMORY)",
		"secure_delete(FAST)",
		"journal_size_limit(67108864)",
	}
}

// Open initializes a SQLite run store, upgrading an older schema in place. The
// caller owns the daemon lock for path.
func Open(path string, clocks ...func() time.Time) (*Store, error) {
	return open(path, migrations, clocks...)
}

// open is Open with the migration steps as a parameter.
func open(path string, steps []string, clocks ...func() time.Time) (*Store, error) {
	options := url.Values{
		"_pragma": commonPragmas(),
		"_txlock": {"immediate"},
	}
	var temp string
	if path == ":memory:" {
		// A private file keeps the WAL locking of a real store: a shared-cache memory
		// database takes table locks that can deadlock its read and write connections.
		f, err := os.CreateTemp("", "goworker-store-*.sqlite")
		if err != nil {
			return nil, fmt.Errorf("create temporary store: %w", err)
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		path, temp = f.Name(), f.Name()
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open store file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: absolute, RawQuery: options.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now, temp: temp}
	if len(clocks) > 0 && clocks[0] != nil {
		s.now = clocks[0]
	}
	if err := s.prepareSchema(context.Background(), absolute, steps); err != nil {
		db.Close()
		return nil, err
	}

	readPragmas := append(commonPragmas(), "query_only(1)")
	readOptions := url.Values{"_pragma": readPragmas}
	readDSN := (&url.URL{Scheme: "file", Path: absolute, RawQuery: readOptions.Encode()}).String()
	s.readDB, err = sql.Open("sqlite", readDSN)
	if err != nil {
		db.Close()
		return nil, err
	}
	s.readDB.SetMaxOpenConns(4)
	return s, nil
}

// Close closes the underlying SQLite database handle.
func (s *Store) Close() error {
	err := errors.Join(s.readDB.Close(), s.db.Close())
	if s.temp != "" {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(s.temp + suffix)
		}
	}
	return err
}

// SetCommitNotifier installs a callback invoked after each successful write transaction.
func (s *Store) SetCommitNotifier(notify func()) {
	s.notify.Store(&notify)
}

func (s *Store) nowMillis() int64 {
	return s.now().UTC().UnixMilli()
}

func (s *Store) write(ctx context.Context, update func(*sql.Tx) error) error {
	return s.writeIf(ctx, func(tx *sql.Tx) (bool, error) {
		return true, update(tx)
	})
}

// committedTasks names the tasks of the events that a transaction added. Every
// write runs it while it holds the only write connection, so it must read just
// those rows: left to choose, SQLite walks the whole events_task index for the
// DISTINCT, and each write gets slower as the log grows.
const committedTasks = "SELECT DISTINCT task_id FROM events NOT INDEXED WHERE seq > ?"

func (s *Store) writeIf(ctx context.Context, update func(*sql.Tx) (bool, error)) (err error) {
	defer func() {
		if failure, ok := errors.AsType[*driver.Error](err); ok && failure.Code() == sqlitelib.SQLITE_FULL {
			err = fmt.Errorf("%w: %w", storage.ErrDiskFull, err)
		}
	}()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scoped := s.scopedNotify.Load()
	var before int64
	if scoped != nil {
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM events").Scan(&before); err != nil {
			return err
		}
	}
	changed, err := update(tx)
	if err != nil || !changed {
		return err
	}
	var taskIDs []string
	if scoped != nil {
		rows, err := tx.QueryContext(ctx, committedTasks, before)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id sql.NullInt64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if id.Valid {
				taskIDs = append(taskIDs, formatID(taskPrefix, id.Int64))
			} else {
				taskIDs = append(taskIDs, "")
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if scoped != nil && *scoped != nil {
		(*scoped)(taskIDs)
	}
	if notify := s.notify.Load(); notify != nil && *notify != nil {
		(*notify)()
	}
	return nil
}

type taskQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// queryer is satisfied by both a database handle and a transaction.
type queryer interface {
	taskQueryer
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type scanner interface {
	Scan(...any) error
}

func findError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return storage.ErrNotFound
	}
	return err
}

// SetClock sets the clock used to check approval deadlines.
func (s *Store) SetClock(now func() time.Time) {
	if now != nil {
		s.now = now
	}
}

// SetScopedCommitNotifier reports task IDs whose events were committed.
func (s *Store) SetScopedCommitNotifier(notify func([]string)) { s.scopedNotify.Store(&notify) }
