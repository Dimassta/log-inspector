// Package jobs описывает предметную область: задание на анализ и его состояния.
// Пакет не зависит ни от БД, ни от HTTP — его используют все остальные слои.
package jobs

import (
	"errors"
	"time"
)

// Status — состояние задания.
type Status string

const (
	StatusQueued  Status = "queued"  // загружено, ждёт свободного worker
	StatusRunning Status = "running" // worker анализирует файл
	StatusDone    Status = "done"    // отчёт готов
	StatusFailed  Status = "failed"  // анализ завершился ошибкой
)

// InterruptedMessage — объяснение для заданий, прерванных остановкой сервиса.
const InterruptedMessage = "обработка прервана перезапуском"

// ErrNotFound — задания с таким id нет.
var ErrNotFound = errors.New("job not found")

// Job — задание на анализ одного файла.
type Job struct {
	ID               int64
	Status           Status
	FilePath         string
	FileSize         int64
	OriginalFilename string // пусто, если клиент не передал имя
	ErrorMessage     string
	CreatedAt        time.Time
	StartedAt        *time.Time // nil — ещё не начиналось
	FinishedAt       *time.Time // nil — ещё не закончилось
}

// NewJob — данные для регистрации нового задания.
type NewJob struct {
	FilePath         string
	FileSize         int64
	OriginalFilename string
}
