-- Содержательное изменение схемы: сохраняем исходное имя загруженного файла.
-- Колонка допускает NULL, поэтому существующие задания остаются корректными.
ALTER TABLE jobs ADD COLUMN original_filename TEXT;

COMMENT ON COLUMN jobs.original_filename IS 'Имя файла, переданное клиентом (?filename=...)';
