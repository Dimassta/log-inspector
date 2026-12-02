// Package analyzer считает статистику по access-логу в формате JSON Lines.
//
// Файл читается построчно (потоково): в памяти одновременно находится только
// одна строка и агрегаты (map) по маршрутам, IP и минутам. Сами записи не хранятся.
package analyzer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// TopN — сколько элементов попадает в каждый «топ» отчёта.
const TopN = 10

// DefaultMaxLineBytes — предел длины строки по умолчанию (64 КиБ).
const DefaultMaxLineBytes = 64 * 1024

// Options — настройки анализа.
type Options struct {
	// MaxLineBytes — максимальная длина одной строки в байтах.
	// Более длинная строка считается ошибкой. 0 — значение по умолчанию.
	MaxLineBytes int
}

// Report — итоговый отчёт. Теги `json:"..."` задают имена полей в JSON
// (snake_case, как в fixtures/expected.json).
type Report struct {
	TotalRequests      int64         `json:"total_requests"`
	ServerErrors       int64         `json:"server_errors"`
	ServerErrorPercent float64       `json:"server_error_percent"`
	TopRoutes          []RouteCount  `json:"top_routes"`
	SlowRoutes         []RouteTiming `json:"slow_routes"`
	TopIPs             []IPCount     `json:"top_ips"`
	ByMinute           []MinuteStat  `json:"by_minute"`
}

// RouteCount — маршрут и число запросов к нему.
type RouteCount struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Requests int64  `json:"requests"`
}

// RouteTiming — маршрут и его средняя длительность.
type RouteTiming struct {
	Method         string  `json:"method"`
	Path           string  `json:"path"`
	Requests       int64   `json:"requests"`
	AvgRequestTime float64 `json:"avg_request_time"`
}

// IPCount — IP-адрес клиента и число его запросов.
type IPCount struct {
	IP       string `json:"ip"`
	Requests int64  `json:"requests"`
}

// MinuteStat — статистика за одну минуту UTC.
type MinuteStat struct {
	Time         string `json:"time"`
	Requests     int64  `json:"requests"`
	ServerErrors int64  `json:"server_errors"`
}

// LineError — ошибка в конкретной строке входного файла.
type LineError struct {
	Line int   // номер строки, начиная с 1
	Err  error // причина
}

func (e *LineError) Error() string { return fmt.Sprintf("line %d: %v", e.Line, e.Err) }
func (e *LineError) Unwrap() error { return e.Err }

// rawRecord — одна строка входа. Поля — указатели, чтобы отличить
// «поле отсутствует» (nil) от «поле равно нулю/пустой строке».
type rawRecord struct {
	Time        *string  `json:"time"`
	IP          *string  `json:"ip"`
	Method      *string  `json:"method"`
	Path        *string  `json:"path"`
	Status      *int     `json:"status"`
	RequestTime *float64 `json:"request_time"`
}

// routeKey — ключ map для маршрута: пара «метод + точный путь».
type routeKey struct {
	Method string
	Path   string
}

type routeAgg struct {
	requests int64
	sumTime  float64
}

type minuteAgg struct {
	requests     int64
	serverErrors int64
}

// aggregator накапливает статистику. Используется одной горутиной,
// поэтому синхронизация (mutex) не нужна.
type aggregator struct {
	total        int64
	serverErrors int64
	routes       map[routeKey]*routeAgg
	ips          map[string]int64
	minutes      map[int64]*minuteAgg // ключ — Unix-время начала минуты
}

func newAggregator() *aggregator {
	return &aggregator{
		routes:  make(map[routeKey]*routeAgg),
		ips:     make(map[string]int64),
		minutes: make(map[int64]*minuteAgg),
	}
}

// Analyze читает JSON Lines из r и строит отчёт.
// При первой некорректной строке возвращает *LineError и nil вместо отчёта:
// частичный отчёт никогда не возвращается.
func Analyze(ctx context.Context, r io.Reader, opts Options) (*Report, error) {
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = DefaultMaxLineBytes
	}

	scanner := bufio.NewScanner(r)
	// Буфер под одну строку (+1 байт на перевод строки).
	// Если строка длиннее, scanner.Scan остановится с ошибкой bufio.ErrTooLong.
	scanner.Buffer(make([]byte, maxLine+1), maxLine+1)

	agg := newAggregator()
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		// Раз в 4096 строк проверяем, не отменили ли анализ (остановка сервиса).
		if lineNo%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue // пустые строки разрешено пропускать
		}
		rec, err := parseLine(line)
		if err != nil {
			return nil, &LineError{Line: lineNo, Err: err}
		}
		agg.add(rec)
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, &LineError{Line: lineNo + 1, Err: fmt.Errorf("line is longer than %d bytes", maxLine)}
		}
		return nil, fmt.Errorf("read input: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return agg.report(), nil
}

// record — проверенная запись, с которой работает агрегатор.
type record struct {
	minute      int64
	ip          string
	method      string
	path        string
	status      int
	requestTime float64
}

func parseLine(line []byte) (record, error) {
	var raw rawRecord
	if err := json.Unmarshal(line, &raw); err != nil {
		return record{}, fmt.Errorf("invalid JSON: %w", err)
	}

	switch {
	case raw.Time == nil:
		return record{}, errors.New(`missing field "time"`)
	case raw.IP == nil:
		return record{}, errors.New(`missing field "ip"`)
	case raw.Method == nil:
		return record{}, errors.New(`missing field "method"`)
	case raw.Path == nil:
		return record{}, errors.New(`missing field "path"`)
	case raw.Status == nil:
		return record{}, errors.New(`missing field "status"`)
	case raw.RequestTime == nil:
		return record{}, errors.New(`missing field "request_time"`)
	}

	t, err := time.Parse(time.RFC3339, *raw.Time)
	if err != nil {
		return record{}, fmt.Errorf("field \"time\" is not RFC 3339: %q", *raw.Time)
	}
	addr, err := netip.ParseAddr(*raw.IP)
	if err != nil {
		return record{}, fmt.Errorf("field \"ip\" is not an IP address: %q", *raw.IP)
	}
	if *raw.Method == "" {
		return record{}, errors.New(`field "method" is empty`)
	}
	path := *raw.Path
	if !strings.HasPrefix(path, "/") {
		return record{}, fmt.Errorf("field \"path\" must start with '/': %q", path)
	}
	if strings.ContainsAny(path, "?#") {
		return record{}, fmt.Errorf("field \"path\" must not contain query or fragment: %q", path)
	}
	if *raw.Status < 100 || *raw.Status > 599 {
		return record{}, fmt.Errorf("field \"status\" must be in 100..599, got %d", *raw.Status)
	}
	rt := *raw.RequestTime
	if math.IsNaN(rt) || math.IsInf(rt, 0) {
		return record{}, errors.New(`field "request_time" must be finite`)
	}
	if rt < 0 {
		return record{}, fmt.Errorf("field \"request_time\" must be non-negative, got %v", rt)
	}

	return record{
		// Округление вниз до начала минуты в UTC.
		minute:      t.UTC().Truncate(time.Minute).Unix(),
		ip:          addr.String(),
		method:      *raw.Method,
		path:        path,
		status:      *raw.Status,
		requestTime: rt,
	}, nil
}

func isServerError(status int) bool { return status >= 500 && status <= 599 }

func (a *aggregator) add(r record) {
	a.total++
	isErr := isServerError(r.status)
	if isErr {
		a.serverErrors++
	}

	key := routeKey{Method: r.method, Path: r.path}
	ra := a.routes[key]
	if ra == nil {
		ra = &routeAgg{}
		a.routes[key] = ra
	}
	ra.requests++
	ra.sumTime += r.requestTime

	a.ips[r.ip]++

	m := a.minutes[r.minute]
	if m == nil {
		m = &minuteAgg{}
		a.minutes[r.minute] = m
	}
	m.requests++
	if isErr {
		m.serverErrors++
	}
}

// lessRoute — лексикографическое сравнение маршрутов для разрешения равенства.
func lessRoute(a, b routeKey) bool {
	if a.Method != b.Method {
		return a.Method < b.Method
	}
	return a.Path < b.Path
}

// average — средняя длительность запроса к маршруту.
func average(r *routeAgg) float64 {
	return r.sumTime / float64(r.requests)
}

func (a *aggregator) report() *Report {
	rep := &Report{
		TotalRequests: a.total,
		ServerErrors:  a.serverErrors,
		// Пустые, но не nil срезы: в JSON будет [], а не null.
		TopRoutes:  []RouteCount{},
		SlowRoutes: []RouteTiming{},
		TopIPs:     []IPCount{},
		ByMinute:   []MinuteStat{},
	}
	if a.total > 0 {
		rep.ServerErrorPercent = float64(a.serverErrors) * 100 / float64(a.total)
	}

	// Собираем ключи map в срез: map в Go не упорядочена, срез можно отсортировать.
	var keys []routeKey
	for k := range a.routes {
		keys = append(keys, k)
	}

	// 1. Топ маршрутов по числу запросов.
	sort.Slice(keys, func(i, j int) bool {
		ri := a.routes[keys[i]]
		rj := a.routes[keys[j]]
		if ri.requests != rj.requests {
			return ri.requests > rj.requests // по убыванию
		}
		return lessRoute(keys[i], keys[j])
	})
	for i, k := range keys {
		if i == TopN {
			break
		}
		rep.TopRoutes = append(rep.TopRoutes, RouteCount{
			Method:   k.Method,
			Path:     k.Path,
			Requests: a.routes[k].requests,
		})
	}

	// 2. Топ маршрутов по средней длительности.
	sort.Slice(keys, func(i, j int) bool {
		ai := average(a.routes[keys[i]])
		aj := average(a.routes[keys[j]])
		if ai != aj {
			return ai > aj
		}
		return lessRoute(keys[i], keys[j])
	})
	for i, k := range keys {
		if i == TopN {
			break
		}
		rep.SlowRoutes = append(rep.SlowRoutes, RouteTiming{
			Method:         k.Method,
			Path:           k.Path,
			Requests:       a.routes[k].requests,
			AvgRequestTime: average(a.routes[k]),
		})
	}

	// 3. Топ IP по числу запросов.
	var ips []string
	for ip := range a.ips {
		ips = append(ips, ip)
	}
	sort.Slice(ips, func(i, j int) bool {
		if a.ips[ips[i]] != a.ips[ips[j]] {
			return a.ips[ips[i]] > a.ips[ips[j]]
		}
		return ips[i] < ips[j]
	})
	for i, ip := range ips {
		if i == TopN {
			break
		}
		rep.TopIPs = append(rep.TopIPs, IPCount{IP: ip, Requests: a.ips[ip]})
	}

	// 4. Минуты по возрастанию.
	var minutes []int64
	for m := range a.minutes {
		minutes = append(minutes, m)
	}
	sort.Slice(minutes, func(i, j int) bool { return minutes[i] < minutes[j] })
	for _, m := range minutes {
		stat := a.minutes[m]
		rep.ByMinute = append(rep.ByMinute, MinuteStat{
			Time:         time.Unix(m, 0).UTC().Format(time.RFC3339),
			Requests:     stat.requests,
			ServerErrors: stat.serverErrors,
		})
	}
	return rep
}
