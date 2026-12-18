# Проверки на ноутбуке

Команды PowerShell 7 из корня проекта после запуска dev по README.

## Автоматические тесты

```powershell
go vet ./...
go test ./...
go mod vendor
docker run --rm -v "${PWD}:/src:ro" -w /src golang:1.27-bookworm go test -race ./...
python demo.py
```

Контрольный файл дал 12 запросов, 3 ошибки 5xx, 25%. Полный JSON совпал с эталоном. invalid.jsonl дал failed, line 2. Проверены 404 и 409. В отдельном запуске с MAX_UPLOAD_BYTES=2000 тело из 2001 байта дало 413. Тесты Go и проверка гонок прошли.

## Очередь и пулы

```powershell
$env:JOB_DELAY='2s'
./stack.ps1 test up -d
./stack.ps1 dev up -d
python workers.py 8081
python workers.py 8080
curl.exe http://127.0.0.1:6061/stats
./stack.ps1 dev exec -T pool sh -c 'PGPASSWORD="$DB_PASSWORD" psql -h 127.0.0.1 -p 6432 -U inspector pgbouncer -c "SHOW POOLS"'
./stack.ps1 dev logs --tail 10 nginx
./stack.ps1 dev logs --tail 15 app
Remove-Item Env:JOB_DELAY
./stack.ps1 dev up -d
./stack.ps1 test down
```

Три файла через 250 мс после загрузки в test дали running/queued/queued, в dev running/running/queued. Задержка нужна только для наблюдения. В test при 30 запросах статуса MaxOpenConnections=1, WaitCount=14, WaitDuration=15189621 нс (суммарно около 15 мс). Это накопительные счётчики процесса. Результат зависит от планирования. Когда соединение занято, следующий запрос ждёт освобождения или таймаута.

sql.DB ограничивает подключения Go к PgBouncer. SHOW POOLS показал transaction для inspector. В этом режиме PgBouncer выдаёт соединение PostgreSQL на время транзакции. Лимит клиентов 50, размер серверного пула задан POOL_SIZE. Поля cl_waiting, sv_active, sv_idle показывают ожидающих клиентов, занятые и свободные серверные соединения.

## Миграции и изоляция

Для повторения на **новом** томе используйте отдельное имя проекта через -p. При повторном запуске эксперимента выберите другое имя.

```powershell
./stack.ps1 test -p inspector-proof run --rm migrate up 1
./stack.ps1 test -p inspector-proof exec -T db psql -U inspector -c "INSERT INTO jobs(file_path,file_size) VALUES ('migration-check',0)"
./stack.ps1 test -p inspector-proof up -d
./stack.ps1 test -p inspector-proof exec -T db psql -U inspector -c "SELECT id,status,file_path,original_filename FROM jobs"
./stack.ps1 test -p inspector-proof down
```

Сначала остановите обычный test, чтобы освободить порт 8081. На ноутбуке после v1 → v2 сохранилась строка id=1 с migration-check и NULL в новом поле. Старт приложения перевёл её из queued в failed. Одновременно в dev id=1 содержал готовый отчёт. После dev down и dev up -d запрос GET /jobs/1/report вернул те же 12 запросов. При повторении используйте свой id.

## Память

```powershell
New-Item -ItemType Directory -Force generated
go run ./cmd/loggen -rows 500000 -seed 42 > generated/big.jsonl
curl.exe -H "Content-Type: application/x-ndjson" --data-binary "@generated/big.jsonl" http://127.0.0.1:8080/jobs
curl.exe -o generated/heap.prof "http://127.0.0.1:6060/debug/pprof/heap?gc=1"
go tool pprof -top -inuse_space generated/heap.prof
go tool pprof -top -alloc_space generated/heap.prof
```

Снимайте профиль сразу после POST без JOB_DELAY. На файле 60 097 901 байт статус во время замера был running. После GC выборка inuse_space показала около 2,5 МиБ живых объектов, преимущественно runtime и database/sql. Это не пиковая память процесса. alloc_space к моменту снимка показал 60,54 МиБ суммарных выделений, из них 56,50 МиБ по стеку parseLine с декодированием JSON и созданием строк. Временные объекты освобождаются. В памяти остаются буфер строки и агрегаты по уникальным маршрутам, IP и минутам. Генератор ограничивает число ключей. На реальных данных оно может расти вместе с файлом.
При первом параллельном опросе dev один GET вернул 500. В серии из 100 запросов и при повторении эксперимента на обоих окружениях ошибка не воспроизвелась. Причина не установлена.
