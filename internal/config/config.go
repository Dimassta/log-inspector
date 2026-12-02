// Package config читает настройки приложения из переменных окружения.
// Так один и тот же Docker-образ работает в dev, test, stage и prod —
// различаются только значения переменных.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"
)

// Config — все настройки приложения.
type Config struct {
	Env      string     // имя окружения: dev, test, stage, prod (только для логов)
	HTTPAddr string     // адрес основного HTTP-сервера, например ":8080"
	DiagAddr string     // адрес диагностики (pprof, DB.Stats); пусто — выключено
	LogLevel slog.Level // уровень логирования: debug, info, warn, error

	DatabaseURL    string        // строка подключения (через PgBouncer)
	DBMaxOpenConns int           // максимум открытых соединений в пуле sql.DB
	DBMaxIdleConns int           // максимум простаивающих соединений
	DBConnMaxLife  time.Duration // время жизни одного соединения
	DBQueryTimeout time.Duration // таймаут одной операции с БД

	UploadDir      string // каталог для загруженных файлов (Docker volume)
	MaxUploadBytes int64  // предел размера загружаемого файла
	MaxLineBytes   int    // предел длины одной строки лога

	Workers         int           // число worker-ов
	PollInterval    time.Duration // как часто worker проверяет очередь в БД
	JobDelay        time.Duration // искусственная задержка перед анализом (для демо), 0 — нет
	ShutdownTimeout time.Duration // сколько ждать завершения при остановке
}

// Load читает конфигурацию из переменных окружения и проверяет её.
func Load() (Config, error) {
	var cfg Config
	var err error

	cfg.Env = getString("APP_ENV", "dev")
	cfg.HTTPAddr = getString("HTTP_ADDR", ":8080")
	cfg.DiagAddr = getString("DIAG_ADDR", "")
	cfg.DatabaseURL = getString("DATABASE_URL", "")
	cfg.UploadDir = getString("UPLOAD_DIR", "./data/uploads")

	if cfg.LogLevel, err = getLogLevel("LOG_LEVEL", slog.LevelInfo); err != nil {
		return cfg, err
	}
	if cfg.DBMaxOpenConns, err = getInt("DB_MAX_OPEN_CONNS", 5); err != nil {
		return cfg, err
	}
	if cfg.DBMaxIdleConns, err = getInt("DB_MAX_IDLE_CONNS", 2); err != nil {
		return cfg, err
	}
	if cfg.DBConnMaxLife, err = getDuration("DB_CONN_MAX_LIFETIME", 30*time.Minute); err != nil {
		return cfg, err
	}
	if cfg.DBQueryTimeout, err = getDuration("DB_QUERY_TIMEOUT", 5*time.Second); err != nil {
		return cfg, err
	}
	maxUpload, err := getInt("MAX_UPLOAD_BYTES", 100*1024*1024) // 100 МиБ
	if err != nil {
		return cfg, err
	}
	cfg.MaxUploadBytes = int64(maxUpload)
	if cfg.MaxLineBytes, err = getInt("MAX_LINE_BYTES", 64*1024); err != nil { // 64 КиБ
		return cfg, err
	}
	if cfg.Workers, err = getInt("WORKERS", 2); err != nil {
		return cfg, err
	}
	if cfg.PollInterval, err = getDuration("POLL_INTERVAL", time.Second); err != nil {
		return cfg, err
	}
	if cfg.JobDelay, err = getDuration("JOB_DELAY", 0); err != nil {
		return cfg, err
	}
	if cfg.ShutdownTimeout, err = getDuration("SHUTDOWN_TIMEOUT", 10*time.Second); err != nil {
		return cfg, err
	}

	// Проверяем, что значения имеют смысл.
	if cfg.DatabaseURL == "" {
		return cfg, fmt.Errorf("DATABASE_URL is required")
	}
	if cfg.Workers < 1 {
		return cfg, fmt.Errorf("WORKERS must be >= 1")
	}
	if cfg.DBMaxOpenConns < 1 {
		return cfg, fmt.Errorf("DB_MAX_OPEN_CONNS must be >= 1")
	}
	if cfg.DBMaxIdleConns < 0 || cfg.DBMaxIdleConns > cfg.DBMaxOpenConns {
		return cfg, fmt.Errorf("DB_MAX_IDLE_CONNS must be between 0 and DB_MAX_OPEN_CONNS")
	}
	if cfg.MaxUploadBytes < 1 || cfg.MaxLineBytes < 1 {
		return cfg, fmt.Errorf("MAX_UPLOAD_BYTES and MAX_LINE_BYTES must be positive")
	}
	if cfg.PollInterval <= 0 || cfg.DBQueryTimeout <= 0 {
		return cfg, fmt.Errorf("POLL_INTERVAL and DB_QUERY_TIMEOUT must be positive")
	}
	return cfg, nil
}

// getString возвращает значение переменной окружения или значение по умолчанию.
func getString(key, defaultValue string) string {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue
	}
	return value
}

func getInt(key string, defaultValue int) (int, error) {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not an integer", key, value)
	}
	return n, nil
}

// getDuration понимает формат Go: 500ms, 5s, 1m30s.
func getDuration(key string, defaultValue time.Duration) (time.Duration, error) {
	value := os.Getenv(key)
	if value == "" {
		return defaultValue, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a duration (examples: 500ms, 5s)", key, value)
	}
	return d, nil
}

func getLogLevel(key string, defaultValue slog.Level) (slog.Level, error) {
	switch os.Getenv(key) {
	case "":
		return defaultValue, nil
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("%s: must be debug, info, warn or error", key)
	}
}
