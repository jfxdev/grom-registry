package database

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	appmigrations "github.com/jfxdev/grom/backend/migrations"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/dialect/sqlitedialect"
	"github.com/uptrace/bun/driver/pgdriver"
	"github.com/uptrace/bun/driver/sqliteshim"
	"github.com/uptrace/bun/migrate"
)

type Kind string

const (
	SQLite   Kind = "sqlite"
	Postgres Kind = "postgres"
)

var sqliteMigrationMu sync.Mutex

// Diagnostics is the safe, live database state exposed through installation
// diagnostics. It intentionally contains no connection details.
type Diagnostics struct {
	Kind      Kind
	Available bool
	Migration MigrationDiagnostics
}

type MigrationDiagnostics struct {
	Status         string
	AppliedVersion string
	AppliedCount   int
	AppliedAt      *time.Time
}

type Inspector struct {
	db   *bun.DB
	kind Kind
}

const (
	MigrationCurrent     = "current"
	MigrationPending     = "pending"
	MigrationUnavailable = "unavailable"
)

func NewInspector(db *bun.DB, kind Kind) *Inspector {
	return &Inspector{db: db, kind: kind}
}

func (inspector *Inspector) Inspect(ctx context.Context) Diagnostics {
	if inspector == nil {
		return Diagnostics{Migration: MigrationDiagnostics{Status: MigrationUnavailable}}
	}
	return Inspect(ctx, inspector.db, inspector.kind)
}

// Inspect reads the current connection and migration state without changing
// either. Startup remains responsible for applying migrations.
func Inspect(ctx context.Context, db *bun.DB, kind Kind) Diagnostics {
	result := Diagnostics{
		Kind:      kind,
		Available: false,
		Migration: MigrationDiagnostics{Status: MigrationUnavailable},
	}
	if db == nil || db.PingContext(ctx) != nil {
		return result
	}
	result.Available = true

	migrator := migrate.NewMigrator(db, appmigrations.Collection, migrate.WithMarkAppliedOnSuccess(true))
	migrations, err := migrator.MigrationsWithStatus(ctx)
	if err != nil {
		return result
	}
	missing, err := migrator.MissingMigrations(ctx)
	if err != nil || len(missing) > 0 {
		return result
	}

	result.Migration.Status = MigrationCurrent
	for _, migration := range migrations {
		if !migration.IsApplied() {
			result.Migration.Status = MigrationPending
			continue
		}
		result.Migration.AppliedVersion = migration.Name
		result.Migration.AppliedCount++
		appliedAt := migration.MigratedAt.UTC()
		result.Migration.AppliedAt = &appliedAt
	}
	return result
}

func Open(ctx context.Context, databaseURL string) (*bun.DB, Kind, error) {
	switch {
	case strings.HasPrefix(databaseURL, "sqlite://"):
		dsn := strings.TrimPrefix(databaseURL, "sqlite://")
		if dsn == "" {
			return nil, "", fmt.Errorf("sqlite database path is empty")
		}
		if dsn != ":memory:" && !strings.HasPrefix(dsn, "file:") {
			if err := os.MkdirAll(filepath.Dir(dsn), 0o750); err != nil {
				return nil, "", fmt.Errorf("create sqlite directory: %w", err)
			}
		}
		separator := "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}
		sqlDB, err := sql.Open(sqliteshim.ShimName, dsn+separator+"_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
		if err != nil {
			return nil, "", fmt.Errorf("open sqlite: %w", err)
		}
		db := bun.NewDB(sqlDB, sqlitedialect.New())
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()
			return nil, "", fmt.Errorf("ping sqlite: %w", err)
		}
		return db, SQLite, nil
	case strings.HasPrefix(databaseURL, "postgres://"), strings.HasPrefix(databaseURL, "postgresql://"):
		if _, err := url.Parse(databaseURL); err != nil {
			return nil, "", fmt.Errorf("parse postgres URL: %w", err)
		}
		sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(databaseURL)))
		db := bun.NewDB(sqlDB, pgdialect.New())
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()
			return nil, "", fmt.Errorf("ping postgres: %w", err)
		}
		return db, Postgres, nil
	default:
		return nil, "", fmt.Errorf("unsupported database URL scheme")
	}
}

func Migrate(ctx context.Context, db *bun.DB, kind Kind, lockWait time.Duration, logger *slog.Logger) error {
	return migrateDatabase(ctx, db, kind, lockWait, logger, appmigrations.Collection, "")
}

// MigrateWithDatabaseURL acquires a process-safe file lock for file-backed
// SQLite databases. Callers that do not have the original URL retain the
// in-process fallback used by isolated in-memory tests.
func MigrateWithDatabaseURL(ctx context.Context, db *bun.DB, kind Kind, databaseURL string, lockWait time.Duration, logger *slog.Logger) error {
	return migrateDatabase(ctx, db, kind, lockWait, logger, appmigrations.Collection, databaseURL)
}

func migrateDatabase(
	ctx context.Context,
	db *bun.DB,
	kind Kind,
	lockWait time.Duration,
	logger *slog.Logger,
	collection *migrate.Migrations,
	databaseURL string,
) error {
	unlock, err := migrationLock(ctx, db, kind, databaseURL, lockWait)
	if err != nil {
		return err
	}
	defer unlock()

	migrator := migrate.NewMigrator(db, collection, migrate.WithMarkAppliedOnSuccess(true))
	if err := migrator.Init(ctx); err != nil {
		return fmt.Errorf("initialize migration history: %w", err)
	}

	started := time.Now()
	group, err := migrator.Migrate(ctx)
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	logger.Info("database migrations complete", "group", group.String(), "duration", time.Since(started))
	return nil
}

func Checkpoint(ctx context.Context, db *bun.DB, kind Kind) error {
	if kind == Postgres {
		return nil
	}
	if kind != SQLite {
		return fmt.Errorf("unsupported database kind")
	}
	if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)"); err != nil {
		return fmt.Errorf("checkpoint sqlite database: %w", err)
	}
	return nil
}

// DumpPostgres creates a portable custom-format logical dump. The password is
// passed only through the child process environment, never its argument list.
func DumpPostgres(ctx context.Context, databaseURL, destination string) error {
	u, err := url.Parse(databaseURL)
	if err != nil {
		return fmt.Errorf("parse postgres URL for backup: %w", err)
	}
	password, _ := u.User.Password()
	u.User = url.User(u.User.Username())
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return fmt.Errorf("create postgres dump directory: %w", err)
	}
	command := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--file="+destination, "--dbname="+u.String())
	command.Env = append(os.Environ(), "PGPASSWORD="+password)
	if _, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("dump postgres database: %w", err)
	}
	return nil
}

func migrationLock(ctx context.Context, db *bun.DB, kind Kind, databaseURL string, wait time.Duration) (func(), error) {
	if kind == SQLite {
		if path := sqliteMigrationLockPath(databaseURL); path != "" {
			return sqliteFileMigrationLock(ctx, path, wait)
		}
		sqliteMigrationMu.Lock()
		return sqliteMigrationMu.Unlock, nil
	}

	lockCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	conn, err := db.Conn(lockCtx)
	if err != nil {
		return nil, fmt.Errorf("acquire postgres migration connection: %w", err)
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		var acquired bool
		if err := conn.QueryRowContext(
			lockCtx, "SELECT pg_try_advisory_lock(?)", int64(0x47524f4d),
		).Scan(&acquired); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("acquire postgres migration lock: %w", err)
		}
		if acquired {
			return func() {
				defer func() { _ = conn.Close() }()
				unlockCtx, unlockCancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
				defer unlockCancel()
				_, _ = conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock(?)", int64(0x47524f4d))
			}, nil
		}
		select {
		case <-lockCtx.Done():
			_ = conn.Close()
			return nil, fmt.Errorf("migration lock timeout: %w", lockCtx.Err())
		case <-ticker.C:
		}
	}
}

func sqliteMigrationLockPath(databaseURL string) string {
	dsn := strings.TrimPrefix(databaseURL, "sqlite://")
	if dsn == "" || dsn == ":memory:" || strings.Contains(dsn, "mode=memory") {
		return ""
	}
	path := strings.SplitN(dsn, "?", 2)[0]
	path = strings.TrimPrefix(path, "file:")
	if path == "" || path == ":memory:" {
		return ""
	}
	return path + ".migration.lock"
}

func sqliteFileMigrationLock(ctx context.Context, path string, wait time.Duration) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open sqlite migration lock: %w", err)
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				_ = file.Close()
			}, nil
		} else if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			_ = file.Close()
			return nil, fmt.Errorf("acquire sqlite migration lock: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, fmt.Errorf("migration lock timeout: %w", ctx.Err())
		case <-deadline.C:
			_ = file.Close()
			return nil, fmt.Errorf("migration lock timeout after %s", wait)
		case <-ticker.C:
		}
	}
}
