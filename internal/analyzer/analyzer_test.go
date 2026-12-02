package analyzer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const eps = 0.000001 // допустимая погрешность из задания

func fixture(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join("..", "..", "fixtures", name)
}

func analyzeString(t *testing.T, input string, opts Options) (*Report, error) {
	t.Helper()
	return Analyze(context.Background(), strings.NewReader(input), opts)
}

// Главный тест: отчёт по контрольному файлу совпадает с expected.json.
func TestAnalyzeControlFixture(t *testing.T) {
	f, err := os.Open(fixture(t, "access.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	got, err := Analyze(context.Background(), f, Options{})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	data, err := os.ReadFile(fixture(t, "expected.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want Report
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	assertReportsEqual(t, got, &want)
}

// Испорченная вторая строка: анализ завершается ошибкой с номером строки.
func TestAnalyzeInvalidFixture(t *testing.T) {
	f, err := os.Open(fixture(t, "invalid.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	rep, err := Analyze(context.Background(), f, Options{})
	if rep != nil {
		t.Fatal("partial report must not be returned on error")
	}
	var lineErr *LineError
	if !errors.As(err, &lineErr) {
		t.Fatalf("want *LineError, got %v", err)
	}
	if lineErr.Line != 2 {
		t.Fatalf("want error on line 2, got line %d (%v)", lineErr.Line, err)
	}
	if !strings.Contains(err.Error(), "request_time") {
		t.Fatalf("error should mention request_time: %v", err)
	}
}

func TestAnalyzeEmptyInput(t *testing.T) {
	for _, input := range []string{"", "\n\n  \n"} {
		rep, err := analyzeString(t, input, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.TotalRequests != 0 || rep.ServerErrors != 0 || rep.ServerErrorPercent != 0 {
			t.Fatalf("counters must be zero: %+v", rep)
		}
		// В JSON должны быть пустые массивы, а не null.
		data, _ := json.Marshal(rep)
		for _, field := range []string{`"top_routes":[]`, `"slow_routes":[]`, `"top_ips":[]`, `"by_minute":[]`} {
			if !strings.Contains(string(data), field) {
				t.Fatalf("want %s in %s", field, data)
			}
		}
	}
}

func line(time, ip, method, path string, status int, rt float64) string {
	return fmt.Sprintf(`{"time":%q,"ip":%q,"method":%q,"path":%q,"status":%d,"request_time":%v}`,
		time, ip, method, path, status, rt) + "\n"
}

func TestAnalyzeValidation(t *testing.T) {
	good := `{"time":"2026-09-05T12:00:01Z","ip":"192.0.2.1","method":"GET","path":"/a","status":200,"request_time":0.1}`
	cases := map[string]string{
		"not json":             `{oops`,
		"missing time":         `{"ip":"192.0.2.1","method":"GET","path":"/a","status":200,"request_time":0.1}`,
		"bad time":             strings.Replace(good, "2026-09-05T12:00:01Z", "05.09.2026 12:00", 1),
		"bad ip":               strings.Replace(good, "192.0.2.1", "999.1.1.1", 1),
		"empty method":         strings.Replace(good, `"GET"`, `""`, 1),
		"path with query":      strings.Replace(good, `"/a"`, `"/a?x=1"`, 1),
		"status too small":     strings.Replace(good, "200", "99", 1),
		"status too big":       strings.Replace(good, "200", "600", 1),
		"status fractional":    strings.Replace(good, "200", "200.5", 1),
		"negative time":        strings.Replace(good, "0.1}", "-0.1}", 1),
		"request_time string":  strings.Replace(good, "0.1}", `"0.1"}`, 1),
		"request_time missing": `{"time":"2026-09-05T12:00:01Z","ip":"192.0.2.1","method":"GET","path":"/a","status":200}`,
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			input := good + "\n\n" + bad + "\n" + good + "\n"
			rep, err := analyzeString(t, input, Options{})
			var lineErr *LineError
			if rep != nil || !errors.As(err, &lineErr) {
				t.Fatalf("want LineError, got rep=%v err=%v", rep, err)
			}
			if lineErr.Line != 3 { // строка 2 пустая и пропускается, но учитывается в нумерации
				t.Fatalf("want line 3, got %d", lineErr.Line)
			}
		})
	}
}

func TestAnalyzeLineTooLong(t *testing.T) {
	input := line("2026-09-05T12:00:01Z", "192.0.2.1", "GET", "/"+strings.Repeat("x", 500), 200, 0.1)
	_, err := analyzeString(t, input, Options{MaxLineBytes: 100})
	var lineErr *LineError
	if !errors.As(err, &lineErr) || lineErr.Line != 1 {
		t.Fatalf("want LineError on line 1, got %v", err)
	}
}

// Сортировка при равенстве показателя и обрезка до 10 элементов.
func TestAnalyzeTiesAndTopN(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 12; i++ {
		// 12 маршрутов и 12 IP по одному запросу и одинаковой длительности.
		b.WriteString(line("2026-09-05T12:00:59+03:00", fmt.Sprintf("192.0.2.%d", 20-i), "GET", fmt.Sprintf("/p%02d", 11-i), 200, 0.5))
	}
	b.WriteString(line("2026-09-05T09:00:00Z", "198.51.100.1", "DELETE", "/p05", 503, 0.5))
	rep, err := analyzeString(t, b.String(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.TopRoutes) != TopN || len(rep.SlowRoutes) != TopN || len(rep.TopIPs) != TopN {
		t.Fatalf("tops must be cut to %d", TopN)
	}
	// Все по 1 запросу → порядок по методу, затем по пути.
	if rep.TopRoutes[0].Method != "DELETE" || rep.TopRoutes[1].Path != "/p00" || rep.TopRoutes[9].Path != "/p08" {
		t.Fatalf("wrong tie order: %+v", rep.TopRoutes)
	}
	// IP сравниваются как строки: "192.0.2.10" < "192.0.2.11" < ... < "192.0.2.9".
	if rep.TopIPs[0].IP != "192.0.2.10" {
		t.Fatalf("wrong ip tie order: %+v", rep.TopIPs)
	}
	// +03:00 переводится в UTC: 12:00:59+03:00 = 09:00:59Z → минута 09:00.
	if len(rep.ByMinute) != 1 || rep.ByMinute[0].Time != "2026-09-05T09:00:00Z" || rep.ByMinute[0].Requests != 13 || rep.ByMinute[0].ServerErrors != 1 {
		t.Fatalf("wrong minutes: %+v", rep.ByMinute)
	}
}

func TestAnalyzeCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Analyze(ctx, strings.NewReader(""), Options{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func assertReportsEqual(t *testing.T, got, want *Report) {
	t.Helper()
	near := func(a, b float64) bool { return math.Abs(a-b) <= eps }

	if got.TotalRequests != want.TotalRequests || got.ServerErrors != want.ServerErrors ||
		!near(got.ServerErrorPercent, want.ServerErrorPercent) {
		t.Fatalf("counters: got %d/%d/%v, want %d/%d/%v", got.TotalRequests, got.ServerErrors, got.ServerErrorPercent,
			want.TotalRequests, want.ServerErrors, want.ServerErrorPercent)
	}
	if fmt.Sprint(got.TopRoutes) != fmt.Sprint(want.TopRoutes) {
		t.Fatalf("top_routes:\n got  %+v\n want %+v", got.TopRoutes, want.TopRoutes)
	}
	if len(got.SlowRoutes) != len(want.SlowRoutes) {
		t.Fatalf("slow_routes len: got %d want %d", len(got.SlowRoutes), len(want.SlowRoutes))
	}
	for i := range want.SlowRoutes {
		g, w := got.SlowRoutes[i], want.SlowRoutes[i]
		if g.Method != w.Method || g.Path != w.Path || g.Requests != w.Requests || !near(g.AvgRequestTime, w.AvgRequestTime) {
			t.Fatalf("slow_routes[%d]: got %+v want %+v", i, g, w)
		}
	}
	if fmt.Sprint(got.TopIPs) != fmt.Sprint(want.TopIPs) {
		t.Fatalf("top_ips:\n got  %+v\n want %+v", got.TopIPs, want.TopIPs)
	}
	if fmt.Sprint(got.ByMinute) != fmt.Sprint(want.ByMinute) {
		t.Fatalf("by_minute:\n got  %+v\n want %+v", got.ByMinute, want.ByMinute)
	}
}
