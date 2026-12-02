package worker

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Dimassta/log-inspector/internal/jobs"
)

// memoryStore — хранилище в памяти для тестов. Его вызывают несколько
// горутин одновременно, поэтому все поля защищены мьютексом.
type memoryStore struct {
	mu        sync.Mutex
	queue     []*jobs.Job
	claimed   map[int64]int // сколько раз выдано каждое задание
	completed map[int64][]byte
	failed    map[int64]string
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		claimed:   make(map[int64]int),
		completed: make(map[int64][]byte),
		failed:    make(map[int64]string),
	}
}

func (s *memoryStore) add(job *jobs.Job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = append(s.queue, job)
}

func (s *memoryStore) ClaimNext(ctx context.Context) (*jobs.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return nil, nil
	}
	job := s.queue[0]
	s.queue = s.queue[1:]
	s.claimed[job.ID]++
	return job, nil
}

func (s *memoryStore) Complete(ctx context.Context, id int64, report []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completed[id] = report
	return nil
}

func (s *memoryStore) Fail(ctx context.Context, id int64, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed[id] = message
	return nil
}

func (s *memoryStore) finished() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.completed) + len(s.failed)
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Несколько worker-ов обрабатывают много заданий: каждое ровно один раз.
// Запускать с флагом -race, чтобы детектор гонок проверил синхронизацию.
func TestPoolProcessesEachJobOnce(t *testing.T) {
	dir := t.TempDir()
	good := writeFile(t, dir, "good.jsonl",
		`{"time":"2026-09-05T12:00:01Z","ip":"192.0.2.1","method":"GET","path":"/a","status":500,"request_time":0.1}`+"\n")
	bad := writeFile(t, dir, "bad.jsonl", "{broken\n")

	store := newMemoryStore()
	const total = 30
	for i := 1; i <= total; i++ {
		path := good
		if i%10 == 0 {
			path = bad // каждое десятое задание с ошибкой
		}
		store.add(&jobs.Job{ID: int64(i), FilePath: path})
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := New(store, Options{Workers: 4, PollInterval: 5 * time.Millisecond}, log)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		pool.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for store.finished() < total {
		if time.Now().After(deadline) {
			t.Fatal("jobs were not processed in time")
		}
		pool.Notify()
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	store.mu.Lock()
	defer store.mu.Unlock()
	for id, n := range store.claimed {
		if n != 1 {
			t.Fatalf("job %d claimed %d times", id, n)
		}
	}
	if len(store.completed) != 27 || len(store.failed) != 3 {
		t.Fatalf("want 27 done and 3 failed, got %d and %d", len(store.completed), len(store.failed))
	}
	if !strings.Contains(store.failed[10], "line 1") {
		t.Fatalf("error must contain line number: %q", store.failed[10])
	}
	if !strings.Contains(string(store.completed[1]), `"server_errors":1`) {
		t.Fatalf("unexpected report: %s", store.completed[1])
	}
}

// При остановке сервиса задание в работе помечается как прерванное.
func TestPoolInterruptedJob(t *testing.T) {
	dir := t.TempDir()
	path := writeFile(t, dir, "a.jsonl", "")
	store := newMemoryStore()
	store.add(&jobs.Job{ID: 1, FilePath: path})

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// Длинная задержка: worker возьмёт задание и будет «думать», пока мы не отменим ctx.
	pool := New(store, Options{Workers: 1, PollInterval: 5 * time.Millisecond, JobDelay: time.Minute}, log)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		pool.Run(ctx)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	<-done

	store.mu.Lock()
	defer store.mu.Unlock()
	if store.failed[1] != jobs.InterruptedMessage {
		t.Fatalf("want interrupted message, got %q", store.failed[1])
	}
}
