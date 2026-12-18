// Package httpapi — HTTP-слой: принимает запросы, проверяет их
// и вызывает хранилище. Сам анализ здесь не выполняется — только регистрация.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Dimassta/log-inspector/internal/jobs"
)

// Store — то, что нужно HTTP-слою от хранилища.
type Store interface {
	Create(ctx context.Context, j jobs.NewJob) (int64, error)
	Get(ctx context.Context, id int64) (jobs.Job, error)
	Report(ctx context.Context, id int64) (jobs.Status, json.RawMessage, error)
}

// Notifier будит worker после появления нового задания.
type Notifier interface {
	Notify()
}

// Handler содержит зависимости обработчиков.
type Handler struct {
	store          Store
	notifier       Notifier
	uploadDir      string
	maxUploadBytes int64
	log            *slog.Logger
}

// New создаёт обработчики API.
func New(store Store, notifier Notifier, uploadDir string, maxUploadBytes int64, log *slog.Logger) *Handler {
	return &Handler{
		store:          store,
		notifier:       notifier,
		uploadDir:      uploadDir,
		maxUploadBytes: maxUploadBytes,
		log:            log,
	}
}

// Routes возвращает маршрутизатор со всеми эндпоинтами.
// Шаблоны вида "GET /jobs/{id}" поддерживаются стандартным http.ServeMux с Go 1.22.
func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", h.health)
	mux.HandleFunc("POST /jobs", h.createJob)
	mux.HandleFunc("GET /jobs/{id}", h.getJob)
	mux.HandleFunc("GET /jobs/{id}/report", h.getReport)
	return mux
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// createJob — POST /jobs. Тело запроса — файл JSON Lines.
// Файл сохраняется на диск, задание регистрируется в БД, ответ 202.
func (h *Handler) createJob(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-ndjson" {
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/x-ndjson")
		return
	}

	// MaxBytesReader вернёт ошибку, если тело больше лимита.
	body := http.MaxBytesReader(w, r.Body, h.maxUploadBytes)

	file, err := os.CreateTemp(h.uploadDir, "upload-*.jsonl")
	if err != nil {
		h.log.Error("create upload file", "err", err)
		writeError(w, http.StatusInternalServerError, "cannot store file")
		return
	}
	path := file.Name()

	size, copyErr := io.Copy(file, body)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(path) // не оставляем недогруженный файл
		var tooLarge *http.MaxBytesError
		if errors.As(copyErr, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("file is larger than %d bytes", h.maxUploadBytes))
			return
		}
		h.log.Warn("read upload", "err", copyErr, "close_err", closeErr)
		writeError(w, http.StatusBadRequest, "cannot read request body")
		return
	}

	id, err := h.store.Create(r.Context(), jobs.NewJob{
		FilePath:         path,
		FileSize:         size,
		OriginalFilename: cleanFilename(r.URL.Query().Get("filename")),
	})
	if err != nil {
		os.Remove(path)
		h.log.Error("create job", "err", err)
		writeError(w, http.StatusInternalServerError, "cannot create job")
		return
	}

	h.log.Info("job created", "job_id", id, "size", size)
	h.notifier.Notify()

	w.Header().Set("Location", fmt.Sprintf("/jobs/%d", id))
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "status": jobs.StatusQueued})
}

// jobResponse — JSON-ответ GET /jobs/{id}.
type jobResponse struct {
	ID               int64      `json:"id"`
	Status           string     `json:"status"`
	Error            string     `json:"error,omitempty"`
	OriginalFilename string     `json:"original_filename,omitempty"`
	FileSize         int64      `json:"file_size"`
	CreatedAt        time.Time  `json:"created_at"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
}

// getJob — GET /jobs/{id}: состояние задания и текст ошибки.
func (h *Handler) getJob(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	job, err := h.store.Get(r.Context(), id)
	if errors.Is(err, jobs.ErrNotFound) {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	if err != nil {
		h.log.Error("get job", "job_id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, jobResponse{
		ID:               job.ID,
		Status:           string(job.Status),
		Error:            job.ErrorMessage,
		OriginalFilename: job.OriginalFilename,
		FileSize:         job.FileSize,
		CreatedAt:        job.CreatedAt,
		StartedAt:        job.StartedAt,
		FinishedAt:       job.FinishedAt,
	})
}

// getReport — GET /jobs/{id}/report: готовый отчёт, иначе 409.
func (h *Handler) getReport(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	status, report, err := h.store.Report(r.Context(), id)
	if errors.Is(err, jobs.ErrNotFound) {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	if err != nil {
		h.log.Error("get report", "job_id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if status != jobs.StatusDone {
		message := "report is not ready yet"
		if status == jobs.StatusFailed {
			message = "job failed, report will not be created"
		}
		writeJSON(w, http.StatusConflict, map[string]string{"error": message, "status": string(status)})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(report)
}

// parseID достаёт {id} из пути. Нечисловой id считается неизвестным.
func parseID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// cleanFilename оставляет только имя файла без каталогов и обрезает длину.
func cleanFilename(name string) string {
	if name == "" {
		return ""
	}
	name = filepath.Base(filepath.ToSlash(name))
	if len(name) > 255 {
		name = name[:255]
	}
	return name
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

// writeError — единый формат ошибок API: {"error": "текст"}.
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
