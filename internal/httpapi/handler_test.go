package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Dimassta/log-inspector/internal/jobs"
)

// fakeStore — хранилище в памяти для тестов HTTP-слоя.
type fakeStore struct {
	mu      sync.Mutex
	jobs    map[int64]jobs.Job
	reports map[int64]json.RawMessage
	nextID  int64
}

func newFakeStore() *fakeStore {
	return &fakeStore{jobs: make(map[int64]jobs.Job), reports: make(map[int64]json.RawMessage)}
}

func (s *fakeStore) Create(ctx context.Context, j jobs.NewJob) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.jobs[s.nextID] = jobs.Job{
		ID: s.nextID, Status: jobs.StatusQueued, FilePath: j.FilePath,
		FileSize: j.FileSize, OriginalFilename: j.OriginalFilename, CreatedAt: time.Now(),
	}
	return s.nextID, nil
}

func (s *fakeStore) Get(ctx context.Context, id int64) (jobs.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return jobs.Job{}, jobs.ErrNotFound
	}
	return j, nil
}

func (s *fakeStore) Report(ctx context.Context, id int64) (jobs.Status, json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return "", nil, jobs.ErrNotFound
	}
	return j.Status, s.reports[id], nil
}

type countingNotifier struct{ calls int }

func (n *countingNotifier) Notify() { n.calls++ }

func setup(t *testing.T, maxUpload int64) (http.Handler, *fakeStore, *countingNotifier) {
	t.Helper()
	store := newFakeStore()
	notifier := &countingNotifier{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := New(store, notifier, t.TempDir(), maxUpload, log)
	return h.Routes(), store, notifier
}

func do(handler http.Handler, method, url, contentType, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestCreateAndGetJob(t *testing.T) {
	handler, store, notifier := setup(t, 1024)

	rec := do(handler, "POST", "/jobs?filename=access.jsonl", "application/x-ndjson", "{}\n")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("want 202, got %d: %s", rec.Code, rec.Body)
	}
	var created struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID != 1 || created.Status != "queued" || notifier.calls != 1 {
		t.Fatalf("unexpected response %+v, notify calls %d", created, notifier.calls)
	}

	// Файл действительно сохранён на диск.
	saved, err := os.ReadFile(store.jobs[1].FilePath)
	if err != nil || string(saved) != "{}\n" {
		t.Fatalf("file not saved: %v %q", err, saved)
	}

	rec = do(handler, "GET", "/jobs/1", "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"original_filename":"access.jsonl"`) {
		t.Fatalf("get job: %d %s", rec.Code, rec.Body)
	}

	// Отчёт ещё не готов → 409.
	rec = do(handler, "GET", "/jobs/1/report", "", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("want 409, got %d", rec.Code)
	}

	// Отчёт готов → 200 и тело отчёта.
	store.mu.Lock()
	j := store.jobs[1]
	j.Status = jobs.StatusDone
	store.jobs[1] = j
	store.reports[1] = json.RawMessage(`{"total_requests":0}`)
	store.mu.Unlock()
	rec = do(handler, "GET", "/jobs/1/report", "", "")
	if rec.Code != http.StatusOK || rec.Body.String() != `{"total_requests":0}` {
		t.Fatalf("report: %d %s", rec.Code, rec.Body)
	}
}

func TestErrors(t *testing.T) {
	handler, _, _ := setup(t, 10)

	cases := []struct {
		name, method, url, contentType, body string
		want                                 int
	}{
		{"unknown job", "GET", "/jobs/999", "", "", http.StatusNotFound},
		{"unknown report", "GET", "/jobs/999/report", "", "", http.StatusNotFound},
		{"bad id", "GET", "/jobs/abc", "", "", http.StatusNotFound},
		{"too large", "POST", "/jobs", "application/x-ndjson", strings.Repeat("x", 11), http.StatusRequestEntityTooLarge},
		{"wrong content type", "POST", "/jobs", "text/plain", "{}", http.StatusUnsupportedMediaType},
		{"health", "GET", "/health", "", "", http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := do(handler, c.method, c.url, c.contentType, c.body)
			if rec.Code != c.want {
				t.Fatalf("want %d, got %d: %s", c.want, rec.Code, rec.Body)
			}
		})
	}
}
