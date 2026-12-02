// Package storage хранит задания в PostgreSQL через стандартный database/sql.
//
// Приложение подключается к PgBouncer в режиме transaction pooling.
// Драйвер lib/pq отправляет параметризованные запросы как безымянные
// prepared statements, поэтому он совместим с этим режимом.
package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	_ "github.com/lib/pq" // регистрирует драйвер "postgres" в database/sql

	"github.com/Dimassta/log-inspector/internal/jobs"
)

// PoolOptions — настройки пула соединений sql.DB.
type PoolOptions struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
}

// Open создаёт единственный на приложение *sql.DB, настраивает пул
// и ждёт, пока БД станет доступна.
func Open(ctx context.Context, url string, opts PoolOptions, log *slog.Logger) (*sql.DB, error) {
	db, err := sql.Open("postgres", url) // соединение ещё не устанавливается
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	db.SetMaxOpenConns(opts.MaxOpenConns)
	db.SetMaxIdleConns(opts.MaxIdleConns)
	db.SetConnMaxLifetime(opts.ConnMaxLifetime)

	// Несколько попыток: при старте контейнеров PgBouncer может подняться чуть позже.
	var pingErr error
	for attempt := 1; attempt <= 10; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		pingErr = db.PingContext(pingCtx)
		cancel()
		if pingErr == nil {
			return db, nil
		}
		log.Warn("database is not ready", "attempt", attempt, "err", pingErr)
		select {
		case <-ctx.Done():
			db.Close()
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	db.Close()
	return nil, fmt.Errorf("ping db: %w", pingErr)
}

// Store — репозиторий заданий.
type Store struct {
	db      *sql.DB
	timeout time.Duration // таймаут каждой операции с БД
}

// New создаёт репозиторий поверх общего пула.
func New(db *sql.DB, timeout time.Duration) *Store {
	return &Store{db: db, timeout: timeout}
}

// withTimeout ограничивает время одной операции с БД.
func (s *Store) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, s.timeout)
}

// Create регистрирует новое задание в состоянии queued и возвращает его id.
func (s *Store) Create(ctx context.Context, j jobs.NewJob) (int64, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()

	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO jobs (status, file_path, file_size, original_filename)
		VALUES ('queued', $1, $2, NULLIF($3, ''))
		RETURNING id`,
		j.FilePath, j.FileSize, j.OriginalFilename,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("insert job: %w", err)
	}
	return id, nil
}

const jobColumns = `id, status, file_path, file_size, COALESCE(original_filename, ''),
	COALESCE(error_message, ''), created_at, started_at, finished_at`

// scanJob читает одну строку результата в структуру Job.
// NULL-значения дат читаются через sql.NullTime.
func scanJob(row *sql.Row) (jobs.Job, error) {
	var (
		j        jobs.Job
		status   string
		started  sql.NullTime
		finished sql.NullTime
	)
	err := row.Scan(&j.ID, &status, &j.FilePath, &j.FileSize, &j.OriginalFilename,
		&j.ErrorMessage, &j.CreatedAt, &started, &finished)
	if err != nil {
		return jobs.Job{}, err
	}
	j.Status = jobs.Status(status)
	if started.Valid {
		j.StartedAt = &started.Time
	}
	if finished.Valid {
		j.FinishedAt = &finished.Time
	}
	return j, nil
}

// Get возвращает задание по id или jobs.ErrNotFound.
func (s *Store) Get(ctx context.Context, id int64) (jobs.Job, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()

	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return jobs.Job{}, jobs.ErrNotFound
	}
	if err != nil {
		return jobs.Job{}, fmt.Errorf("select job %d: %w", id, err)
	}
	return j, nil
}

// Report возвращает состояние задания и готовый отчёт (nil, если отчёта нет).
func (s *Store) Report(ctx context.Context, id int64) (jobs.Status, json.RawMessage, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()

	var (
		status string
		report []byte
	)
	err := s.db.QueryRowContext(ctx, `SELECT status, report FROM jobs WHERE id = $1`, id).Scan(&status, &report)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, jobs.ErrNotFound
	}
	if err != nil {
		return "", nil, fmt.Errorf("select report %d: %w", id, err)
	}
	return jobs.Status(status), report, nil
}

// ClaimNext атомарно забирает самое старое задание queued и переводит его в running.
// Возвращает (nil, nil), если очередь пуста.
//
// SELECT ... FOR UPDATE SKIP LOCKED блокирует выбранную строку до конца транзакции,
// а строки, уже заблокированные другими worker, пропускает. Поэтому два worker
// никогда не получат одно и то же задание.
func (s *Store) ClaimNext(ctx context.Context) (*jobs.Job, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	// Если до Commit дело не дошло — откатываем. После успешного Commit
	// Rollback ничего не делает (возвращает sql.ErrTxDone), это безопасно.
	defer tx.Rollback()

	var id int64
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM jobs
		WHERE status = 'queued'
		ORDER BY id
		LIMIT 1
		FOR UPDATE SKIP LOCKED`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // очередь пуста
	}
	if err != nil {
		return nil, fmt.Errorf("select queued job: %w", err)
	}

	j, err := scanJob(tx.QueryRowContext(ctx, `
		UPDATE jobs SET status = 'running', started_at = now()
		WHERE id = $1
		RETURNING `+jobColumns, id))
	if err != nil {
		return nil, fmt.Errorf("mark job %d running: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return &j, nil
}

// Complete сохраняет отчёт и переводит задание в done.
func (s *Store) Complete(ctx context.Context, id int64, report []byte) error {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()

	res, err := s.db.ExecContext(ctx, `
		UPDATE jobs SET status = 'done', report = $2, finished_at = now()
		WHERE id = $1 AND status = 'running'`, id, report)
	if err != nil {
		return fmt.Errorf("complete job %d: %w", id, err)
	}
	return expectOneRow(res, id)
}

// Fail переводит задание в failed с текстом ошибки.
func (s *Store) Fail(ctx context.Context, id int64, message string) error {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()

	res, err := s.db.ExecContext(ctx, `
		UPDATE jobs SET status = 'failed', error_message = $2, finished_at = now()
		WHERE id = $1 AND status IN ('queued', 'running')`, id, message)
	if err != nil {
		return fmt.Errorf("fail job %d: %w", id, err)
	}
	return expectOneRow(res, id)
}

// FailUnfinished вызывается при старте единственной реплики: задания,
// оставшиеся в queued/running после остановки, помечаются failed.
func (s *Store) FailUnfinished(ctx context.Context, message string) (int64, error) {
	ctx, cancel := s.withTimeout(ctx)
	defer cancel()

	res, err := s.db.ExecContext(ctx, `
		UPDATE jobs SET status = 'failed', error_message = $1, finished_at = now()
		WHERE status IN ('queued', 'running')`, message)
	if err != nil {
		return 0, fmt.Errorf("fail unfinished jobs: %w", err)
	}
	return res.RowsAffected()
}

func expectOneRow(res sql.Result, id int64) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("job %d: unexpected state (rows affected: %d)", id, n)
	}
	return nil
}
