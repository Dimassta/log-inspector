// Package worker запускает фиксированное число worker-ов, которые
// забирают задания из БД и анализируют файлы в фоне.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/Dimassta/log-inspector/internal/analyzer"
	"github.com/Dimassta/log-inspector/internal/jobs"
)

// Store — то, что нужно worker-у от хранилища.
// Интерфейс позволяет в тестах подставить хранилище в памяти вместо PostgreSQL.
type Store interface {
	ClaimNext(ctx context.Context) (*jobs.Job, error)
	Complete(ctx context.Context, id int64, report []byte) error
	Fail(ctx context.Context, id int64, message string) error
}

// Options — настройки пула.
type Options struct {
	Workers      int           // сколько worker-ов запустить
	PollInterval time.Duration // пауза между проверками пустой очереди
	JobDelay     time.Duration // искусственная задержка перед анализом (для демо)
	MaxLineBytes int           // предел длины строки для анализатора
}

// Pool — пул worker-ов.
type Pool struct {
	store Store
	opts  Options
	log   *slog.Logger
	wake  chan struct{} // сигнал «появилось новое задание»
}

// New создаёт пул. Запуск — методом Run.
func New(store Store, opts Options, log *slog.Logger) *Pool {
	return &Pool{
		store: store,
		opts:  opts,
		log:   log,
		wake:  make(chan struct{}, 1),
	}
}

// Notify будит один спящий worker, чтобы он не ждал PollInterval.
// Вызывается HTTP-обработчиком после регистрации задания. Не блокируется:
// если сигнал уже лежит в канале, второй не нужен.
func (p *Pool) Notify() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Run запускает worker-ы и ждёт, пока все они завершатся (после отмены ctx).
func (p *Pool) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 1; i <= p.opts.Workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			p.runWorker(ctx, workerID)
		}(i)
	}
	p.log.Info("workers started", "count", p.opts.Workers)
	wg.Wait()
	p.log.Info("workers stopped")
}

// runWorker — бесконечный цикл одного worker-а.
func (p *Pool) runWorker(ctx context.Context, workerID int) {
	log := p.log.With("worker", workerID)
	for {
		if ctx.Err() != nil {
			return // сервис останавливается
		}

		job, err := p.store.ClaimNext(ctx)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("claim job", "err", err)
			}
			p.sleep(ctx)
			continue
		}
		if job == nil {
			p.sleep(ctx) // очередь пуста
			continue
		}

		p.process(ctx, log.With("job_id", job.ID), job)
	}
}

// sleep ждёт PollInterval, сигнала Notify или остановки — что раньше.
func (p *Pool) sleep(ctx context.Context) {
	timer := time.NewTimer(p.opts.PollInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-p.wake:
	case <-timer.C:
	}
}

// process анализирует один файл и сохраняет результат.
// Задание обрабатывается только этим worker-ом: ClaimNext выдал его ровно одному.
func (p *Pool) process(ctx context.Context, log *slog.Logger, job *jobs.Job) {
	log.Info("job started", "file", job.FilePath, "size", job.FileSize)
	start := time.Now()

	report, err := p.analyze(ctx, job)
	if err != nil {
		message := err.Error()
		if ctx.Err() != nil {
			// Остановка сервиса: ctx уже отменён, поэтому запись в БД
			// делаем с новым контекстом (таймаут добавит Store).
			message = jobs.InterruptedMessage
			ctx = context.Background()
		}
		log.Warn("job failed", "err", message, "duration", time.Since(start))
		if err := p.store.Fail(ctx, job.ID, message); err != nil {
			log.Error("save failed status", "err", err)
		}
		return
	}

	data, err := json.Marshal(report)
	if err != nil {
		log.Error("marshal report", "err", err)
		if err := p.store.Fail(ctx, job.ID, "internal error: cannot encode report"); err != nil {
			log.Error("save failed status", "err", err)
		}
		return
	}
	if err := p.store.Complete(ctx, job.ID, data); err != nil {
		log.Error("save report", "err", err)
		return
	}
	log.Info("job done", "requests", report.TotalRequests, "duration", time.Since(start))
}

// analyze открывает файл и прогоняет его через анализатор.
func (p *Pool) analyze(ctx context.Context, job *jobs.Job) (*analyzer.Report, error) {
	// Отключаемая задержка: чтобы на демо было видно состояния queued/running.
	if p.opts.JobDelay > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(p.opts.JobDelay):
		}
	}

	f, err := os.Open(job.FilePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("uploaded file not found")
		}
		return nil, err
	}
	defer f.Close() // файл закрывается при любом исходе

	return analyzer.Analyze(ctx, f, analyzer.Options{MaxLineBytes: p.opts.MaxLineBytes})
}
