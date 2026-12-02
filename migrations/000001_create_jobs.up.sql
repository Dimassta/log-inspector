-- Начальная схема: таблица заданий на анализ логов.
BEGIN;

CREATE TABLE jobs (
    id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    status        TEXT        NOT NULL DEFAULT 'queued',
    file_path     TEXT        NOT NULL,          -- путь к загруженному файлу в Docker volume
    file_size     BIGINT      NOT NULL,          -- размер файла в байтах
    error_message TEXT,                          -- текст ошибки для status = 'failed'
    report        JSONB,                         -- готовый отчёт для status = 'done'
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at    TIMESTAMPTZ,
    finished_at   TIMESTAMPTZ,

    CONSTRAINT jobs_status_check
        CHECK (status IN ('queued', 'running', 'done', 'failed')),
    -- Отчёт есть тогда и только тогда, когда задание успешно завершено:
    -- частичный отчёт не может оказаться в БД.
    CONSTRAINT jobs_report_only_when_done
        CHECK ((status = 'done' AND report IS NOT NULL)
            OR (status <> 'done' AND report IS NULL)),
    CONSTRAINT jobs_file_size_check
        CHECK (file_size >= 0)
);

-- Частичный индекс: worker быстро находит самое старое ожидающее задание.
CREATE INDEX jobs_queued_idx ON jobs (id) WHERE status = 'queued';

COMMENT ON TABLE jobs IS 'Задания на анализ access-логов';

COMMIT;
